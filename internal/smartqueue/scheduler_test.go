package smartqueue_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestEnableReadsSettingsSavesMergingSnapshotThenPausesMatching(t *testing.T) {
	cases := []struct {
		name    string
		merging bool
	}{
		{name: "remembers automatic merging", merging: true},
		{name: "absent automatic merging is false", merging: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnableEnv(t)
			env.api.settings = printago.StoreSettings{
				AutomaticQueueMatching: true,
				PlateMerging:           printago.PlateMerging{AutomaticMerging: tc.merging},
			}

			if err := env.sched.Enable(context.Background()); err != nil {
				t.Fatalf("Enable() error = %v", err)
			}

			if env.api.enabledAtGet {
				t.Fatal("state file was enabled before settings were read")
			}
			if !env.api.enabledAtPatch ||
				!env.api.stateAtPatch.HasMergingSnapshot ||
				env.api.stateAtPatch.AutomaticMerging != tc.merging ||
				!slices.Equal(env.api.stateAtPatch.PrioritizedJobIDs, []string{"keep"}) {
				t.Fatalf("state when settings were patched = %+v, want enabled with merging %v and prioritize keep", env.api.stateAtPatch, tc.merging)
			}
			assertCallOrder(t, env.api.calls, "get-settings", "patch-settings")
			if len(env.api.updates) != 1 {
				t.Fatalf("settings patches = %d, want 1", len(env.api.updates))
			}
			assertMatchingPaused(t, env.api.updates[0])
			assertState(t, env.path, smartqueue.State{
				Enabled:            true,
				HasMergingSnapshot: true,
				AutomaticMerging:   tc.merging,
				PrioritizedJobIDs:  []string{"keep"},
			})
			assertEnabled(t, env.sched.Snapshot())
			assertNoTagOrQueue(t, env.api.calls)
		})
	}
}

func TestEnableKeepsSavedAutomaticMerging(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
		PrioritizedJobIDs:  []string{"keep"},
	})
	env.api.settings.PlateMerging.AutomaticMerging = false

	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}

	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
		PrioritizedJobIDs:  []string{"keep"},
	})
	if !env.api.stateAtPatch.HasMergingSnapshot || !env.api.stateAtPatch.AutomaticMerging {
		t.Fatalf("state at settings patch = %+v, want the saved merging snapshot", env.api.stateAtPatch)
	}
	assertMatchingPaused(t, env.api.updates[0])
	assertNoTagOrQueue(t, env.api.calls)
}

func TestEnableTruncationRetriesMissingJobIDs(t *testing.T) {
	env := newEnableEnv(t)
	env.api.printers = []printago.Printer{{ID: "p1", Name: "Alpha"}}
	env.api.jobs = []printago.PrintJob{pendingJob("a", time.Hour), pendingJob("b", 3*time.Hour)}
	env.api.groupScript = []scriptedMatch{
		{result: printago.GroupMatchingResult{
			Truncated: true,
			Groups: []printago.MatchGroup{{
				RepresentativePrintJobID: "a",
				MemberPrintJobIDs:        []string{"a"},
				Printers: []printago.MatchPrinterVerdict{{
					PrinterID: "p1",
					Matched:   true,
				}},
			}},
		}},
		{result: printago.GroupMatchingResult{
			Groups: []printago.MatchGroup{{
				RepresentativePrintJobID: "b",
				MemberPrintJobIDs:        []string{"b"},
				Printers: []printago.MatchPrinterVerdict{{
					PrinterID: "p1",
					Matched:   true,
				}},
			}},
		}},
	}

	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	assertNoTagOrQueue(t, env.api.calls)
	if slices.Contains(env.api.calls, "group-matching") {
		t.Fatalf("calls = %v, want Enable to return before group matching", env.api.calls)
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if len(env.api.groupIDs) != 2 ||
		!slices.Equal(env.api.groupIDs[0], []string{"a", "b"}) ||
		!slices.Equal(env.api.groupIDs[1], []string{"b"}) {
		t.Fatalf("group matching ids = %#v, want [a b] then [b]", env.api.groupIDs)
	}
	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	assertRow(t, snap, "b", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, snap, "a", smartqueue.Row{Status: smartqueue.StatusWaiting})
}

func TestEnableNamedTruncationDoesNotParkOrRun(t *testing.T) {
	env := newEnableEnv(t)
	env.api.jobs = []printago.PrintJob{pendingJob("job-1", time.Hour), pendingJob("job-2", time.Hour)}
	env.api.groupScript = []scriptedMatch{
		{result: printago.GroupMatchingResult{Truncated: true}},
		{result: printago.GroupMatchingResult{Truncated: true}},
	}

	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v, want the settings call to succeed", err)
	}
	assertNoTagOrQueue(t, env.api.calls)

	err := env.sched.Poll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("Poll() error = %v, want truncation", err)
	}
	assertNoTagOrQueue(t, env.api.calls)
	if len(env.api.groupIDs) != 2 || !slices.Equal(env.api.groupIDs[1], []string{"job-1", "job-2"}) {
		t.Fatalf("group matching ids = %#v, want a named retry of the omitted jobs", env.api.groupIDs)
	}
	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	if len(snap.Rows) != 0 {
		t.Fatalf("rows = %#v, want the omitted jobs left unpublished", snap.Rows)
	}
}

func TestEnableWritesReservationsPublishesPlanAndRunsQueue(t *testing.T) {
	t.Run("empty failed check", func(t *testing.T) {
		env := newEnableEnv(t)

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		assertNoTagOrQueue(t, env.api.calls)
		if slices.Contains(env.api.calls, "get-slots") || slices.Contains(env.api.calls, "get-jobs") {
			t.Fatalf("calls = %v, want Enable to return before reading the queue", env.api.calls)
		}

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		if snap.Err != "" {
			t.Fatalf("Err = %q, want empty", snap.Err)
		}
		assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		assertRow(t, snap, "young", smartqueue.Row{Status: smartqueue.StatusWaiting})
		assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
			"old": {"filament.type": "PLA", "printer.id": "p1"},
		})
		assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"young"}, add: []string{"buddy-hold"}})
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
		if slices.Contains(env.api.calls, "troubleshoot") {
			t.Fatal("Poll troubleshot a group with no tags-match failure")
		}
		if len(env.api.groupIDs) != 1 || !slices.Equal(env.api.groupIDs[0], []string{"young", "old"}) {
			t.Fatalf("group matching ids = %#v, want [young old]", env.api.groupIDs)
		}
		assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
		assertCallOrder(t, env.api.calls, "set-user-tags", "update-tags")
		assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
	})

	t.Run("staggered-start-hold", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", true, "staggered-start-hold")

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		assertNoTagOrQueue(t, env.api.calls)
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
	})
}

func TestEnableDoesNotRunQueueWhenNoAssignedPrinterIsReady(t *testing.T) {
	t.Run("assigned printer failed ready", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", true, "ready")

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
			"job-1": {"filament.type": "PLA", "printer.id": "p1"},
		})
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}
	})

	t.Run("no assignment", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", false, "material-match")

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "job-1", smartqueue.Row{Status: smartqueue.StatusIncompatible})
		assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"job-1"}, add: []string{"buddy-hold"}})
		if len(env.api.tagPatches) != 0 {
			t.Fatalf("tag patches = %#v, want the park tag on the batch route", env.api.tagPatches)
		}
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}
	})
}

func TestEnableTagsMatchReadyCheckGatesRunQueue(t *testing.T) {
	t.Run("failed ready does not run", func(t *testing.T) {
		env := newEnableEnv(t)
		setTagsMatchReady(env.api, false)

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
			"job-1": {"filament.type": "PLA", "printer.id": "p1"},
		})
		if !slices.Equal(env.api.troubleIDs, []string{"job-1"}) {
			t.Fatalf("troubleshoot ids = %#v, want [job-1]", env.api.troubleIDs)
		}
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}
	})

	t.Run("passed ready runs", func(t *testing.T) {
		env := newEnableEnv(t)
		setTagsMatchReady(env.api, true)

		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
	})
}

func setTagsMatchReady(api *enableAPI, readyPassed bool) {
	api.setSingleJob("job-1", false, "tags-match")
	api.trouble = printago.MatchingTroubleshootResult{
		Printers: []printago.TroubleshootPrinter{{
			PrinterID: "p1",
			Checks: []printago.TroubleshootCheck{
				{Code: "ready", Passed: readyPassed},
				{
					Code:   "tags-match",
					Passed: false,
					Comparisons: []printago.TroubleshootComparison{
						{Key: "printer.id", Requirement: "p1", Matched: false},
						{Key: "buddy-hold", Requirement: "buddy-hold", Matched: false},
						{Key: "filament.type", Requirement: "PLA", Matched: true},
					},
				},
			},
		}},
	}
}

func TestEnableRunQueueErrorPublishesPlanSetsErr(t *testing.T) {
	env := newEnableEnv(t)
	env.api.setSingleJob("job-1", true, "")
	env.api.runErr = errors.New("queue run failed")

	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v, want the settings call to succeed", err)
	}
	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.runErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.runErr)
	}

	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	if snap.Err != err.Error() {
		t.Fatalf("Err = %q, want %q", snap.Err, err.Error())
	}
	assertRow(t, snap, "job-1", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	if len(env.api.tagPatches) != 1 {
		t.Fatalf("tag patches = %d, want 1 before the queue run", len(env.api.tagPatches))
	}
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
}

func TestEnableStateFileErrorLeavesEnabledFalseAndSkipsSettingsPatch(t *testing.T) {
	api := &enableAPI{
		settings: printago.StoreSettings{PlateMerging: printago.PlateMerging{AutomaticMerging: true}},
	}
	api.setSingleJob("job-1", true, "")
	path := blockedStatePath(t)
	sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Hour, StateFile: path})

	err := sched.Enable(context.Background())
	if err == nil {
		t.Fatal("Enable() error = nil, want a state file error")
	}
	if slices.Contains(api.calls, "patch-settings") || slices.Contains(api.calls, "update-tags") || slices.Contains(api.calls, "set-user-tags") || slices.Contains(api.calls, "run-queue") {
		t.Fatalf("calls = %v, want no settings patch, reservation, or queue run", api.calls)
	}
	snap := sched.Snapshot()
	if snap != nil && snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want enabled false", snap)
	}
	if _, loadErr := smartqueue.LoadState(path); loadErr == nil {
		t.Fatal("LoadState() succeeded, want no enabled state file")
	}
}

func TestEnableSettingsPatchErrorLeavesEnabledTrue(t *testing.T) {
	env := newEnableEnv(t)
	env.api.updateErr = errors.New("patch settings")

	err := env.sched.Enable(context.Background())
	if !errors.Is(err, env.api.updateErr) {
		t.Fatalf("Enable() error = %v, want %v", err, env.api.updateErr)
	}

	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
		PrioritizedJobIDs:  []string{"keep"},
	})
	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	if _, ok := snap.Rows["old"]; ok {
		t.Fatalf("rows = %#v, want no new plan", snap.Rows)
	}
	for _, call := range env.api.calls {
		switch call {
		case "get-jobs", "get-printers", "get-slots", "group-matching", "troubleshoot", "update-tags", "set-user-tags", "run-queue":
			t.Fatalf("calls = %v, want no recompute after the settings patch failed", env.api.calls)
		}
	}
}

func TestEnableSnapshotEnabledAfterStateSaveWhenLaterStepsFail(t *testing.T) {
	t.Run("settings patch", func(t *testing.T) {
		env := newEnableEnv(t)
		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.updateErr = errors.New("patch settings")
		env.api.printers = []printago.Printer{{ID: "p2", Name: "Beta"}}
		env.api.setSingleJob("beta", true, "")

		err := env.sched.Enable(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("Enable() error = %v, want %v", err, env.api.updateErr)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		if _, ok := snap.Rows["beta"]; ok {
			t.Fatalf("rows = %#v, want the previous plan", snap.Rows)
		}
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
		assertNoTagOrQueue(t, callsAfter(env.api.calls, "patch-settings"))
	})

	t.Run("reservation write", func(t *testing.T) {
		env := newEnableEnv(t)
		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.tagErr = errors.New("tag patch")
		env.api.printers = []printago.Printer{{ID: "p2", Name: "Beta"}}
		env.api.setSingleJob("beta", true, "")
		env.api.resetCalls()

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.tagErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.tagErr)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		if _, ok := snap.Rows["beta"]; ok {
			t.Fatalf("rows = %#v, want the previous plan", snap.Rows)
		}
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}
		if len(env.api.tagPatches) == 0 && len(env.api.userTags) == 0 {
			t.Fatal("reservation write was not attempted")
		}
	})

	t.Run("queue run", func(t *testing.T) {
		env := newEnableEnv(t)
		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.runErr = errors.New("queue run failed")
		env.api.printers = []printago.Printer{{ID: "p2", Name: "Beta"}}
		env.api.setSingleJob("beta", true, "")
		env.api.resetCalls()

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.runErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.runErr)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		if snap.Err != err.Error() {
			t.Fatalf("Err = %q, want %q", snap.Err, err.Error())
		}
		assertRow(t, snap, "beta", smartqueue.Row{PrinterID: "p2", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 1})
		if _, ok := snap.Rows["old"]; ok {
			t.Fatalf("rows = %#v, want the new plan", snap.Rows)
		}
	})
}

func TestEnableFailureBeforeReserveIsRetriedWhenSignaturesMatch(t *testing.T) {
	cases := []struct {
		name     string
		prepare  func(*enableAPI)
		fail     func(*enableAPI)
		clear    func(*enableAPI)
		checkErr bool
	}{
		{
			name:  "jobs",
			fail:  func(api *enableAPI) { api.jobsErr = errors.New("jobs") },
			clear: func(api *enableAPI) { api.jobsErr = nil },
		},
		{
			name:  "group matching",
			fail:  func(api *enableAPI) { api.groupErr = errors.New("matching") },
			clear: func(api *enableAPI) { api.groupErr = nil },
		},
		{
			name:    "troubleshoot",
			prepare: func(api *enableAPI) { setTagsMatchReady(api, true) },
			fail:    func(api *enableAPI) { api.troubleErr = errors.New("troubleshoot") },
			clear:   func(api *enableAPI) { api.troubleErr = nil },
		},
		{
			name:     "reserve",
			fail:     func(api *enableAPI) { api.tagErr = errors.New("tag patch") },
			clear:    func(api *enableAPI) { api.tagErr = nil },
			checkErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnableEnv(t)
			if tc.prepare != nil {
				tc.prepare(env.api)
			}
			if err := env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("Poll() error = %v", err)
			}
			if len(env.api.tagPatches) != 0 || len(env.api.userTags) != 0 || len(env.api.updates) != 0 {
				t.Fatalf("patches while off: tags %#v user %#v settings %#v", env.api.tagPatches, env.api.userTags, env.api.updates)
			}
			before := env.sched.Snapshot()

			if err := env.sched.Enable(context.Background()); err != nil {
				t.Fatalf("Enable() error = %v, want the switch saved before reconcile", err)
			}
			assertNoTagOrQueue(t, env.api.calls)
			tc.fail(env.api)
			err := env.sched.Poll(context.Background())
			if err == nil {
				t.Fatal("Poll() error = nil, want a failure before reserve succeeded")
			}
			failed := env.sched.Snapshot()
			assertEnabled(t, failed)
			if !maps.Equal(before.Rows, failed.Rows) {
				t.Fatalf("rows = %#v, want %#v", failed.Rows, before.Rows)
			}
			if tc.checkErr && failed.Err != err.Error() {
				t.Fatalf("Err = %q, want %q", failed.Err, err.Error())
			}
			if slices.Contains(env.api.calls, "run-queue") {
				t.Fatalf("calls = %v, want no queue run before reserve succeeds", env.api.calls)
			}

			tc.clear(env.api)
			env.api.resetCalls()
			if err = env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("Poll() error = %v", err)
			}
			if len(env.api.tagPatches) == 0 && len(env.api.userTags) == 0 {
				t.Fatal("reservation diff was not retried")
			}
			if slices.Contains(env.api.calls, "patch-settings") {
				t.Fatalf("calls = %v, want no settings patch", env.api.calls)
			}
		})
	}
}

func TestEnableRunQueueErrorIsRetriedWhenSignaturesMatch(t *testing.T) {
	env := newEnableEnv(t)
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	env.api.runErr = errors.New("queue run failed")
	env.api.resetCalls()

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.runErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.runErr)
	}
	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	if snap.Err != err.Error() {
		t.Fatalf("Err = %q, want %q", snap.Err, err.Error())
	}
	assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	assertRow(t, snap, "young", smartqueue.Row{Status: smartqueue.StatusWaiting})
	if len(env.api.tagPatches) == 0 && len(env.api.userTags) == 0 {
		t.Fatal("Poll did not write reservations")
	}

	env.api.runErr = nil
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
	assertNoJobOrSettingsPatches(t, env.api)
	if env.sched.Snapshot().Err != "" {
		t.Fatalf("Err = %q, want empty after the retry", env.sched.Snapshot().Err)
	}
}

func TestEnableSuccessLeavesUnchangedPollIdle(t *testing.T) {
	t.Run("queue run finished", func(t *testing.T) {
		env := newEnableEnv(t)
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		assertNoTagOrQueue(t, env.api.calls)
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}

		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertNoPrintagoWrites(t, env.api)
		assertRow(t, env.sched.Snapshot(), "old", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
	})

	t.Run("no assigned printer is ready", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", true, "ready")
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		if err := env.sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}

		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertNoPrintagoWrites(t, env.api)
		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
	})
}

func TestEnableTroubleshootsRepresentativeTagsMatch(t *testing.T) {
	env := newEnableEnv(t)
	env.api.setSingleJob("job-1", false, "tags-match")
	env.api.trouble = printago.MatchingTroubleshootResult{
		Printers: []printago.TroubleshootPrinter{{
			PrinterID: "p1",
			Checks: []printago.TroubleshootCheck{{
				Code: "tags-match",
				Comparisons: []printago.TroubleshootComparison{{
					Key:     "filament.type",
					Matched: false,
				}},
			}},
		}},
	}

	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	assertNoTagOrQueue(t, env.api.calls)
	if slices.Contains(env.api.calls, "troubleshoot") {
		t.Fatalf("calls = %v, want Enable to return before troubleshoot", env.api.calls)
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if !slices.Equal(env.api.troubleIDs, []string{"job-1"}) {
		t.Fatalf("troubleshoot ids = %#v, want [job-1]", env.api.troubleIDs)
	}
	snap := env.sched.Snapshot()
	assertRow(t, snap, "job-1", smartqueue.Row{Status: smartqueue.StatusIncompatible})
	assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"job-1"}, add: []string{"buddy-hold"}})
	if env.api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
	}
}

func TestDisableClearsManagedTagsRestoresMergingThenSavesOff(t *testing.T) {
	cases := []struct {
		name    string
		merging bool
	}{
		{name: "restores automatic merging", merging: true},
		{name: "restores automatic merging off", merging: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := enabledScheduler(t, tc.merging)
			before := env.sched.Snapshot()
			parentID := "plate"
			unreadable := taggedJob("unreadable", map[string]string{
				"filament.type": "PLA",
				"printer.id":    "p9",
				"user.tags":     "&=buddy-hold",
			})
			unreadable.CreatedAt = "not-a-time"
			child := taggedJob("child", map[string]string{
				"filament.type": "PLA",
				"printer.id":    "p-old",
				"user.tags":     "not-an-and-list",
			})
			child.ParentJobID = &parentID
			env.api.jobs = []printago.PrintJob{
				taggedJob("pinned", map[string]string{
					"filament.type": "PLA",
					"nozzle.size":   "0.4",
					"printer.id":    "p-old",
					"user.tags":     "&=nozzle|buddy-hold",
				}),
				taggedJob("parked", map[string]string{
					"filament.type": "PLA",
					"user.tags":     "&=buddy-hold",
				}),
				taggedJob("clean", map[string]string{
					"filament.type": "PLA",
					"user.tags":     "&=nozzle",
				}),
				child,
				unreadable,
			}
			env.api.groups = oneGroup("pinned", []string{"pinned", "parked", "clean", "child", "unreadable"}, "p1", true, "")

			if err := env.sched.Disable(context.Background()); err != nil {
				t.Fatalf("Disable() error = %v", err)
			}

			assertNoTagOrQueue(t, env.api.calls)
			if len(env.api.updates) != 1 {
				t.Fatalf("settings patches = %d, want 1", len(env.api.updates))
			}
			assertMatchingRestored(t, env.api.updates[0], tc.merging)
			if env.api.stateAtPatch.Enabled || !env.api.stateAtPatch.HasMergingSnapshot || env.api.stateAtPatch.AutomaticMerging != tc.merging {
				t.Fatalf("state when settings were patched = %+v, want enabled false with merging %v", env.api.stateAtPatch, tc.merging)
			}
			assertState(t, env.path, smartqueue.State{
				Enabled:            false,
				HasMergingSnapshot: false,
				AutomaticMerging:   tc.merging,
				PrioritizedJobIDs:  []string{"keep"},
			})
			assertDisabledKeepsRows(t, before, env.sched.Snapshot())
			if env.api.runCalls != 0 {
				t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
			}

			env.api.resetCalls()
			if err := env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("Poll() error = %v", err)
			}
			assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"parked"}, remove: []string{"buddy-hold"}})
			assertPatchIDs(t, env.api.tagPatches, "unreadable", "pinned")
			assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
				"pinned": {
					"filament.type": "PLA",
					"nozzle.size":   "0.4",
					"user.tags":     "&=nozzle",
				},
				"unreadable": {
					"filament.type": "PLA",
				},
			})
			if slices.Contains(env.api.calls, "patch-settings") {
				t.Fatalf("calls = %v, want clears without another settings patch", env.api.calls)
			}
		})
	}

	t.Run("absent snapshot stays false", func(t *testing.T) {
		env := enabledScheduler(t, true)
		if err := smartqueue.SaveState(env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: false,
			AutomaticMerging:   true,
			PrioritizedJobIDs:  []string{"keep"},
		}); err != nil {
			t.Fatal(err)
		}
		before := env.sched.Snapshot()
		env.api.jobs = []printago.PrintJob{
			taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p1"}),
		}

		if err := env.sched.Disable(context.Background()); err != nil {
			t.Fatalf("Disable() error = %v", err)
		}

		if len(env.api.updates) != 1 {
			t.Fatalf("settings patches = %d, want 1", len(env.api.updates))
		}
		assertMatchingRestored(t, env.api.updates[0], false)
		assertNoTagOrQueue(t, env.api.calls)
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: false,
			AutomaticMerging:   false,
			PrioritizedJobIDs:  []string{"keep"},
		})
		assertDisabledKeepsRows(t, before, env.sched.Snapshot())
	})
}

func TestDisableSettingsErrorLeavesSwitchOff(t *testing.T) {
	t.Run("dirty jobs do not block the switch", func(t *testing.T) {
		env := enabledScheduler(t, true)
		before := env.sched.Snapshot()
		env.api.jobsErr = errors.New("jobs")
		env.api.tagErr = errors.New("tag patch")
		env.api.jobs = []printago.PrintJob{
			taggedJob("bad", map[string]string{"filament.type": "PLA", "user.tags": "not-an-and-list"}),
			taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p1"}),
		}

		if err := env.sched.Disable(context.Background()); err != nil {
			t.Fatalf("Disable() error = %v, want the switch saved without reading jobs", err)
		}
		assertNoTagOrQueue(t, env.api.calls)
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: false,
			AutomaticMerging:   true,
			PrioritizedJobIDs:  []string{"keep"},
		})
		assertDisabledKeepsRows(t, before, env.sched.Snapshot())
	})

	t.Run("settings patch", func(t *testing.T) {
		env := enabledScheduler(t, true)
		before := env.sched.Snapshot()
		env.api.updateErr = errors.New("patch settings")
		env.api.jobs = []printago.PrintJob{
			taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p1"}),
		}

		err := env.sched.Disable(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("Disable() error = %v, want %v", err, env.api.updateErr)
		}

		if env.api.stateAtPatch.Enabled || !env.api.stateAtPatch.HasMergingSnapshot {
			t.Fatalf("state when settings were patched = %+v, want enabled false with the merging snapshot kept", env.api.stateAtPatch)
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
			PrioritizedJobIDs:  []string{"keep"},
		})
		snap := env.sched.Snapshot()
		if snap == nil || snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want the saved off switch", snap)
		}
		if before == nil || !maps.Equal(before.Rows, snap.Rows) {
			t.Fatalf("rows = %#v, want %#v", snap, before)
		}
		assertNoTagOrQueue(t, env.api.calls)
	})
}

func TestDisableWithoutSnapshotRetriesRestore(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
	})
	env.api.updateErr = errors.New("restore")

	err := env.sched.Disable(context.Background())
	if !errors.Is(err, env.api.updateErr) {
		t.Fatalf("Disable() error = %v, want %v", err, env.api.updateErr)
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: true,
		AutomaticMerging:   false,
	})

	env.api.updateErr = nil
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if len(env.api.updates) != 1 {
		t.Fatalf("settings patches = %d, want the restore retried", len(env.api.updates))
	}
	assertMatchingRestored(t, env.api.updates[0], false)
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   false,
	})
}

func TestDisableOverlappingPauseRestoresMatching(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
	release, entered := blockFirstSettingsCall(env.api)

	pollDone := make(chan error, 1)
	go func() {
		pollDone <- env.sched.Poll(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("pause settings call did not start")
	}

	disableDone := make(chan error, 1)
	go func() {
		disableDone <- env.sched.Disable(context.Background())
	}()
	waitForEnabled(t, env.path, false)
	if err := finishSettingsOverlap(t, release, disableDone, "Disable"); err != nil {
		t.Fatalf("Disable() error = %v", err)
	}
	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Poll did not return after the overlapping pause")
	}

	assertMatchingRestored(t, lastFinishedSettings(t, env.api), true)
	assertNoTagOrQueue(t, env.api.calls)
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
	})

	env.api.duringSettings = nil
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("follow-up Poll() error = %v", err)
	}
	if slices.Contains(env.api.calls, "patch-settings") {
		last := lastFinishedSettings(t, env.api)
		if last.AutomaticQueueMatching == nil || !*last.AutomaticQueueMatching {
			t.Fatalf("follow-up settings = %#v, want matching left on", last)
		}
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
	})
}

func TestEnableOverlappingRestorePausesMatching(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
	release, entered := blockFirstSettingsCall(env.api)

	pollDone := make(chan error, 1)
	go func() {
		pollDone <- env.sched.Poll(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("restore settings call did not start")
	}

	enableDone := make(chan error, 1)
	go func() {
		enableDone <- env.sched.Enable(context.Background())
	}()
	if err := finishSettingsOverlap(t, release, enableDone, "Enable"); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Poll did not return after the overlapping restore")
	}

	assertMatchingPaused(t, lastFinishedSettings(t, env.api))
	assertNoTagOrQueue(t, env.api.calls)
	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})

	env.api.duringSettings = nil
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("follow-up Poll() error = %v", err)
	}
	assertMatchingPaused(t, lastFinishedSettings(t, env.api))
	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
}

func TestEnableOverlappingRestorePersistsPostRestoreMerging(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
	env.api.settings = printago.StoreSettings{
		AutomaticQueueMatching: false,
		PlateMerging:           printago.PlateMerging{AutomaticMerging: false},
	}
	releaseRestore, restoreEntered := blockFirstSettingsCall(env.api)
	releaseGet := make(chan struct{})
	getEntered := make(chan struct{})
	var getOnce sync.Once
	env.api.duringGet = func() {
		getOnce.Do(func() {
			close(getEntered)
			<-releaseGet
		})
	}
	var restoreOnce sync.Once
	var getReleaseOnce sync.Once
	finishRestore := func() { restoreOnce.Do(func() { close(releaseRestore) }) }
	finishGet := func() { getReleaseOnce.Do(func() { close(releaseGet) }) }
	defer finishGet()
	defer finishRestore()

	disableDone := make(chan error, 1)
	go func() {
		disableDone <- env.sched.Disable(context.Background())
	}()
	select {
	case <-restoreEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("restore settings call did not start")
	}

	enableDone := make(chan error, 1)
	go func() {
		enableDone <- env.sched.Enable(context.Background())
	}()
	overlapped := waitForOverlappingSettingsRead(t, getEntered)
	if overlapped {
		finishRestore()
		if err := waitCall(t, disableDone, "Disable"); err != nil {
			t.Fatalf("Disable() error = %v", err)
		}
		state, err := smartqueue.LoadState(env.path)
		if err != nil {
			t.Fatal(err)
		}
		if state.HasMergingSnapshot || state.Enabled {
			t.Fatalf("state before Enable saved = %+v, want the restore to finish and clear the snapshot first", state)
		}
		finishGet()
	} else {
		finishGet()
		finishRestore()
		if err := waitCall(t, disableDone, "Disable"); err != nil {
			t.Fatalf("Disable() error = %v", err)
		}
	}
	if err := waitCall(t, enableDone, "Enable"); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}

	env.api.mu.Lock()
	mergingAtGet := env.api.mergingAtGet
	env.api.mu.Unlock()
	if !mergingAtGet {
		t.Fatal("Enable read plate merging while it was still paused, before the restore finished")
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})

	env.api.duringSettings = nil
	env.api.duringGet = nil
	if err := env.sched.Disable(context.Background()); err != nil {
		t.Fatalf("later Disable() error = %v", err)
	}
	assertMatchingRestored(t, lastFinishedSettings(t, env.api), true)
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
	})
}

func TestEnableStaleSettingsReadKeepsNewerOff(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
		PrioritizedJobIDs:  []string{"keep"},
	})
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	env.api.duringGet = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()

	enableDone := make(chan error, 1)
	go func() {
		enableDone <- env.sched.Enable(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Enable did not read settings")
	}

	disableDone := make(chan error, 1)
	go func() {
		disableDone <- env.sched.Disable(context.Background())
	}()
	waitForEnabled(t, env.path, false)
	finish()

	if err := waitCall(t, enableDone, "Enable"); err != nil {
		t.Fatalf("Enable() error = %v, want nil after a newer off", err)
	}
	if err := waitCall(t, disableDone, "Disable"); err != nil {
		t.Fatalf("Disable() error = %v", err)
	}

	state, err := smartqueue.LoadState(env.path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Enabled || !state.AutomaticMerging {
		t.Fatalf("state = %+v, want enabled false and the previous merging value true", state)
	}
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want off", snap)
	}
	assertMatchingRestored(t, lastFinishedSettings(t, env.api), true)

	env.api.duringGet = nil
	env.api.resetCalls()
	if pollErr := env.sched.Poll(context.Background()); pollErr != nil {
		t.Fatalf("follow-up Poll() error = %v", pollErr)
	}
	if slices.Contains(env.api.calls, "patch-settings") {
		last := lastFinishedSettings(t, env.api)
		if last.AutomaticQueueMatching == nil || !*last.AutomaticQueueMatching {
			t.Fatalf("follow-up settings = %#v, want matching left on", last)
		}
	}
	state, err = smartqueue.LoadState(env.path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Enabled {
		t.Fatalf("state after follow-up = %+v, want enabled false", state)
	}
}

func TestSettingsTurnCancelReturnsContextError(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		release, entered := blockFirstSettingsCall(env.api)
		var releaseOnce sync.Once
		finish := func() { releaseOnce.Do(func() { close(release) }) }
		defer finish()

		pollDone := make(chan error, 1)
		go func() {
			pollDone <- env.sched.Poll(context.Background())
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("pause settings call did not start")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		disableDone := make(chan error, 1)
		go func() {
			disableDone <- env.sched.Disable(ctx)
		}()
		waitForSettingsTurn(t, "Disable")
		if state, err := smartqueue.LoadState(env.path); err != nil || state.Enabled {
			t.Fatalf("state = %+v, %v, want the off switch saved before the settings turn", state, err)
		}

		cancel()
		select {
		case err := <-disableDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Disable() error = %v, want context canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Disable did not return ctx.Err() while the settings call was in flight")
		}
		select {
		case err := <-pollDone:
			t.Fatalf("Poll returned %v before the in-flight settings call was released", err)
		default:
		}

		finish()
		if err := waitCall(t, pollDone, "Poll"); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.duringSettings = nil
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("follow-up Poll() error = %v", err)
		}
		assertMatchingRestored(t, lastFinishedSettings(t, env.api), true)
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: false,
			AutomaticMerging:   true,
		})
	})

	t.Run("read", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		release, entered := blockFirstSettingsCall(env.api)
		var releaseOnce sync.Once
		finish := func() { releaseOnce.Do(func() { close(release) }) }
		defer finish()

		pollDone := make(chan error, 1)
		go func() {
			pollDone <- env.sched.Poll(context.Background())
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("restore settings call did not start")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		enableDone := make(chan error, 1)
		go func() {
			enableDone <- env.sched.Enable(ctx)
		}()
		waitForSettingsTurn(t, "Enable")

		cancel()
		select {
		case err := <-enableDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Enable() error = %v, want context canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Enable did not return ctx.Err() while the settings call was in flight")
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})

		finish()
		if err := waitCall(t, pollDone, "Poll"); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: false,
			AutomaticMerging:   true,
		})
	})
}

func blockFirstSettingsCall(api *enableAPI) (chan struct{}, <-chan struct{}) {
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	api.duringSettings = func() {
		block := false
		once.Do(func() {
			block = true
			close(entered)
		})
		if block {
			<-release
		}
	}
	return release, entered
}

func waitForOverlappingSettingsRead(t *testing.T, getEntered <-chan struct{}) bool {
	t.Helper()
	deadline := time.After(2 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-getEntered:
			return true
		case <-ticker.C:
			if enableWaitingForSettingsLock() {
				return false
			}
		case <-deadline:
			t.Fatal("Enable did not read settings or wait for the in-flight restore")
		}
	}
}

func enableWaitingForSettingsLock() bool {
	return switchWaitingForSettings("Enable")
}

func waitForSettingsTurn(t *testing.T, name string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if switchWaitingForSettings(name) {
				return
			}
		case <-deadline:
			t.Fatalf("%s did not wait for the in-flight settings call", name)
		}
	}
}

func waitCall(t *testing.T, done <-chan error, name string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not return", name)
	}
	return nil
}

func waitForEnabled(t *testing.T, path string, enabled bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state, err := smartqueue.LoadState(path)
		if err == nil && state.Enabled == enabled {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("state enabled did not become %v", enabled)
}

func finishSettingsOverlap(t *testing.T, release chan struct{}, done <-chan error, switchName string) error {
	t.Helper()
	deadline := time.After(2 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			close(release)
			return err
		case <-ticker.C:
			if switchWaitingForSettings(switchName) {
				close(release)
				select {
				case err := <-done:
					return err
				case <-time.After(2 * time.Second):
					t.Fatalf("%s did not return after the in-flight settings call", switchName)
				}
			}
		case <-deadline:
			t.Fatalf("%s did not finish or wait to update settings", switchName)
		}
	}
}

func switchWaitingForSettings(name string) bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	needle := ".(*Scheduler)." + name + "("
	for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
		if !strings.Contains(stack, needle) {
			continue
		}
		if strings.Contains(stack, "UpdateStoreSettings") || strings.Contains(stack, "GetStoreSettings") {
			continue
		}
		if !strings.Contains(stack, "[sync.Mutex.Lock]") && !strings.Contains(stack, "[select]") {
			continue
		}
		if strings.Contains(stack, "updateSettings") || strings.Contains(stack, "beginSettings") {
			return true
		}
		if name == "Enable" {
			return true
		}
	}
	return false
}

func lastFinishedSettings(t *testing.T, api *enableAPI) printago.StoreSettingsUpdate {
	t.Helper()
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.finishedSettings) == 0 {
		t.Fatal("no finished settings updates")
	}
	return api.finishedSettings[len(api.finishedSettings)-1]
}

func enabledScheduler(t *testing.T, merging bool) *enableEnv {
	t.Helper()
	env := newEnableEnv(t)
	env.api.settings.AutomaticQueueMatching = false
	env.api.settings.PlateMerging.AutomaticMerging = merging
	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	env.api.resetCalls()
	return env
}

func taggedJob(id string, tags map[string]string) printago.PrintJob {
	job := pendingJob(id, time.Hour)
	job.RequiredPrinterTags = tags
	return job
}

func assertDisabledKeepsRows(t *testing.T, before, after *smartqueue.Plan) {
	t.Helper()
	if after == nil || after.Enabled {
		t.Fatalf("Snapshot() = %+v, want enabled false", after)
	}
	if before == nil || !maps.Equal(before.Rows, after.Rows) {
		t.Fatalf("rows = %#v, want %#v", after, before)
	}
}

func assertPatchIDs(t *testing.T, got []tagPatch, ids ...string) {
	t.Helper()
	gotIDs := make([]string, len(got))
	for i, patch := range got {
		gotIDs[i] = patch.id
	}
	if !slices.Equal(gotIDs, ids) {
		t.Fatalf("patched ids = %#v, want %#v", gotIDs, ids)
	}
}

func assertMatchingRestored(t *testing.T, update printago.StoreSettingsUpdate, merging bool) {
	t.Helper()
	if update.AutomaticQueueMatching == nil || !*update.AutomaticQueueMatching {
		t.Fatalf("automaticQueueMatching = %v, want true", update.AutomaticQueueMatching)
	}
	if update.PlateMerging == nil || update.PlateMerging.AutomaticMerging == nil || *update.PlateMerging.AutomaticMerging != merging {
		t.Fatalf("plateMerging = %#v, want automaticMerging %v", update.PlateMerging, merging)
	}
}

type enableEnv struct {
	api   *enableAPI
	sched *smartqueue.Scheduler
	path  string
}

func newEnableEnv(t *testing.T) *enableEnv {
	t.Helper()
	api := &enableAPI{}
	api.setOlderWins()
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := smartqueue.SaveState(path, smartqueue.State{PrioritizedJobIDs: []string{"keep"}}); err != nil {
		t.Fatal(err)
	}
	api.statePath = path
	sched := smartqueue.NewScheduler(api, smartqueue.Config{
		HalfLife:     30 * time.Minute,
		PollInterval: time.Hour,
		StateFile:    path,
	})
	return &enableEnv{api: api, sched: sched, path: path}
}

func blockedStatePath(t *testing.T) string {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(parent, "smart-queue.json")
}

func assertEnabled(t *testing.T, snap *smartqueue.Plan) {
	t.Helper()
	if snap == nil || !snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want enabled", snap)
	}
}

func assertRow(t *testing.T, snap *smartqueue.Plan, id string, want smartqueue.Row) {
	t.Helper()
	if snap == nil {
		t.Fatal("Snapshot() = nil")
	}
	got, ok := snap.Rows[id]
	if !ok || got != want {
		t.Fatalf("row %s = %+v, want %+v in %#v", id, got, want, snap.Rows)
	}
}

func assertTagPatches(t *testing.T, got []tagPatch, want map[string]map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("patches = %#v, want %#v", got, want)
	}
	for _, patch := range got {
		if !maps.Equal(patch.tags, want[patch.id]) {
			t.Fatalf("patch %s = %#v, want %#v", patch.id, patch.tags, want[patch.id])
		}
	}
}

func assertState(t *testing.T, path string, want smartqueue.State) {
	t.Helper()
	got, err := smartqueue.LoadState(path)
	if err != nil {
		t.Fatalf("LoadState() error = %v", err)
	}
	if got.Enabled != want.Enabled ||
		got.HasMergingSnapshot != want.HasMergingSnapshot ||
		got.AutomaticMerging != want.AutomaticMerging ||
		!slices.Equal(got.PrioritizedJobIDs, want.PrioritizedJobIDs) {
		t.Fatalf("state = %+v, want %+v", got, want)
	}
}

func assertMatchingPaused(t *testing.T, update printago.StoreSettingsUpdate) {
	t.Helper()
	if update.AutomaticQueueMatching == nil || *update.AutomaticQueueMatching {
		t.Fatalf("automaticQueueMatching = %v, want false", update.AutomaticQueueMatching)
	}
	if update.PlateMerging == nil || update.PlateMerging.AutomaticMerging == nil || *update.PlateMerging.AutomaticMerging {
		t.Fatalf("plateMerging = %#v, want automaticMerging false", update.PlateMerging)
	}
}

func assertCallOrder(t *testing.T, calls []string, earlier, later string) {
	t.Helper()
	ie, il := slices.Index(calls, earlier), slices.Index(calls, later)
	if ie < 0 || il < 0 || ie > il {
		t.Fatalf("calls = %v, want %s before %s", calls, earlier, later)
	}
}

type tagPatch struct {
	id   string
	tags map[string]string
}

type userTagCall struct {
	ids    []string
	add    []string
	remove []string
}

type observedDeadline struct {
	call     string
	deadline time.Time
	at       time.Time
}

type enableAPI struct {
	settings             printago.StoreSettings
	settingsErr          error
	updateErr            error
	updates              []printago.StoreSettingsUpdate
	jobs                 []printago.PrintJob
	jobsErr              error
	printers             []printago.Printer
	groups               printago.GroupMatchingResult
	groupErr             error
	groupIDs             [][]string
	trouble              printago.MatchingTroubleshootResult
	troubleErr           error
	troubleIDs           []string
	tagPatches           []tagPatch
	userTags             []userTagCall
	tagErr               error
	userTagErrFn         func(ids []string) error
	pinErrFn             func(id string) error
	runErr               error
	runCalls             int
	calls                []string
	deadlines            []observedDeadline
	duringTag            func()
	duringSettings       func()
	duringGet            func()
	duringRun            func()
	mergingAtGet         bool
	finishedSettings     []printago.StoreSettingsUpdate
	userTagSeen          chan struct{}
	statePath            string
	enabledAtGet         bool
	enabledAtPatch       bool
	stateAtPatch         smartqueue.State
	slots                []printago.PrinterSlot
	slotsErr             error
	printersErr          error
	groupScript          []scriptedMatch
	prioritizedAtMatch   []string
	moveErr              error
	moved                []string
	stateAtMove          smartqueue.State
	prioritizedAtReserve []string
	jobsSeen             chan struct{}
	mu                   sync.Mutex
}

type scriptedMatch struct {
	result printago.GroupMatchingResult
	err    error
}

func (a *enableAPI) resetCalls() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = nil
	a.updates = nil
	a.tagPatches = nil
	a.userTags = nil
	a.deadlines = nil
	a.runCalls = 0
	a.enabledAtPatch = false
	a.stateAtPatch = smartqueue.State{}
	a.prioritizedAtMatch = nil
	a.moved = nil
	a.stateAtMove = smartqueue.State{}
	a.prioritizedAtReserve = nil
}

func (a *enableAPI) setOlderWins() {
	a.settings = printago.StoreSettings{PlateMerging: printago.PlateMerging{AutomaticMerging: true}}
	a.printers = []printago.Printer{{ID: "p1", Name: "Alpha"}}
	a.jobs = []printago.PrintJob{pendingJob("young", time.Hour), pendingJob("old", 2*time.Hour)}
	a.groups = oneGroup("young", []string{"young", "old"}, "p1", true, "")
}

func (a *enableAPI) setSingleJob(id string, matched bool, failed string) {
	if len(a.printers) == 0 {
		a.printers = []printago.Printer{{ID: "p1", Name: "Alpha"}}
	}
	a.jobs = []printago.PrintJob{pendingJob(id, time.Hour)}
	a.groups = oneGroup(id, []string{id}, a.printers[0].ID, matched, failed)
}

func pendingJob(id string, age time.Duration) printago.PrintJob {
	return printago.PrintJob{
		ID:                  id,
		Priority:            100,
		CreatedAt:           time.Now().UTC().Add(-age).Format(time.RFC3339),
		RequiredPrinterTags: map[string]string{"filament.type": "PLA"},
	}
}

func oneGroup(rep string, members []string, printerID string, matched bool, failed string) printago.GroupMatchingResult {
	return printago.GroupMatchingResult{
		Groups: []printago.MatchGroup{{
			RepresentativePrintJobID: rep,
			MemberPrintJobIDs:        members,
			Printers: []printago.MatchPrinterVerdict{{
				PrinterID:        printerID,
				Matched:          matched,
				FirstFailedCheck: failed,
			}},
		}},
	}
}

func (a *enableAPI) GetPrinters(context.Context) ([]printago.Printer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "get-printers")
	if a.printersErr != nil {
		return nil, a.printersErr
	}
	return a.printers, nil
}

func (a *enableAPI) GetPrinterSlots(context.Context) ([]printago.PrinterSlot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "get-slots")
	if a.slotsErr != nil {
		return nil, a.slotsErr
	}
	return a.slots, nil
}

func (a *enableAPI) GetMaterials(context.Context) ([]printago.Material, error) {
	return nil, nil
}

func (a *enableAPI) GetMaterialVariants(context.Context) ([]printago.MaterialVariant, error) {
	return nil, nil
}

func (a *enableAPI) UpdatePrinterTags(context.Context, string, []string) error {
	return nil
}

func (a *enableAPI) ConfirmPrinterReady(context.Context, string, bool) error {
	return nil
}

func (a *enableAPI) GetPrintJobs(context.Context) ([]printago.PrintJob, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "get-jobs")
	if a.jobsSeen != nil {
		close(a.jobsSeen)
		a.jobsSeen = nil
	}
	if a.jobsErr != nil {
		return nil, a.jobsErr
	}
	return append([]printago.PrintJob(nil), a.jobs...), nil
}

func (a *enableAPI) GetPrintJob(context.Context, string) (printago.PrintJob, error) {
	return printago.PrintJob{}, nil
}

func (a *enableAPI) GetPrintJobsByStatus(context.Context, string) ([]printago.PrintJob, error) {
	return nil, nil
}

func (a *enableAPI) GetActivePrintJobs(context.Context) ([]printago.PrintJob, error) {
	return nil, nil
}

func (a *enableAPI) GetPrintJobTelemetry(context.Context, string) (printago.PrintTelemetry, error) {
	return printago.PrintTelemetry{}, nil
}

func (a *enableAPI) GetPartMaterialAssignments(context.Context, string) ([]printago.PartMaterialAssignment, error) {
	return nil, nil
}

func (a *enableAPI) CancelPrintJob(context.Context, string) error { return nil }

func (a *enableAPI) PausePrintJob(context.Context, string) error { return nil }

func (a *enableAPI) ResumePrintJob(context.Context, string) error { return nil }

func (a *enableAPI) SendPrinterCommand(context.Context, string, string) error { return nil }

func (a *enableAPI) SetChamberLight(context.Context, string, bool) error { return nil }

func (a *enableAPI) PrioritizePrintJob(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "move-to-front")
	a.moved = append(a.moved, id)
	if a.statePath != "" {
		if state, err := smartqueue.LoadState(a.statePath); err == nil {
			a.stateAtMove = state
		}
	}
	return a.moveErr
}

func (a *enableAPI) SetPrintJobUserTags(ctx context.Context, ids, add, remove []string) error {
	a.mu.Lock()
	a.noteDeadlineLocked(ctx, "set-user-tags")
	a.calls = append(a.calls, "set-user-tags")
	call := userTagCall{
		ids:    append([]string(nil), ids...),
		add:    append([]string(nil), add...),
		remove: append([]string(nil), remove...),
	}
	a.userTags = append(a.userTags, call)
	err := a.tagErr
	fn := a.userTagErrFn
	hook := a.duringTag
	seen := a.userTagSeen
	a.mu.Unlock()
	if fn != nil {
		err = fn(call.ids)
	}
	if err == nil {
		a.mu.Lock()
		for _, id := range ids {
			a.addRemoveUserTagsLocked(id, add, remove)
		}
		a.mu.Unlock()
	}
	if seen != nil {
		select {
		case seen <- struct{}{}:
		default:
		}
	}
	if hook != nil {
		hook()
	}
	return err
}

func (a *enableAPI) UpdatePrintJobTags(ctx context.Context, id string, tags map[string]string) error {
	a.mu.Lock()
	a.noteDeadlineLocked(ctx, "update-tags")
	a.calls = append(a.calls, "update-tags")
	cloned := maps.Clone(tags)
	a.tagPatches = append(a.tagPatches, tagPatch{id: id, tags: cloned})
	if a.prioritizedAtReserve == nil && a.statePath != "" {
		if state, err := smartqueue.LoadState(a.statePath); err == nil {
			a.prioritizedAtReserve = append([]string(nil), state.PrioritizedJobIDs...)
		}
	}
	err := a.tagErr
	fn := a.pinErrFn
	hook := a.duringTag
	a.mu.Unlock()
	if fn != nil {
		err = fn(id)
	}
	if err == nil {
		a.mu.Lock()
		a.writeJobTagsLocked(id, cloned)
		a.mu.Unlock()
	}
	if hook != nil {
		hook()
	}
	return err
}

func (a *enableAPI) GetStoreSettings(ctx context.Context) (printago.StoreSettings, error) {
	a.mu.Lock()
	a.noteDeadlineLocked(ctx, "get-settings")
	a.calls = append(a.calls, "get-settings")
	if a.statePath != "" {
		if state, err := smartqueue.LoadState(a.statePath); err == nil {
			a.enabledAtGet = state.Enabled
		}
	}
	err := a.settingsErr
	settings := a.settings
	a.mergingAtGet = settings.PlateMerging.AutomaticMerging
	hook := a.duringGet
	a.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return printago.StoreSettings{}, err
	}
	return settings, nil
}

func (a *enableAPI) UpdateStoreSettings(ctx context.Context, update printago.StoreSettingsUpdate) error {
	a.mu.Lock()
	a.noteDeadlineLocked(ctx, "patch-settings")
	a.calls = append(a.calls, "patch-settings")
	a.updates = append(a.updates, update)
	if a.statePath != "" {
		if state, err := smartqueue.LoadState(a.statePath); err == nil {
			a.enabledAtPatch = state.Enabled
			a.stateAtPatch = state
		}
	}
	err := a.updateErr
	hook := a.duringSettings
	a.mu.Unlock()
	if hook != nil {
		hook()
	}
	a.mu.Lock()
	if err == nil {
		a.applyUpdateLocked(update)
	}
	a.finishedSettings = append(a.finishedSettings, update)
	a.mu.Unlock()
	return err
}

func (a *enableAPI) applyUpdateLocked(update printago.StoreSettingsUpdate) {
	if update.AutomaticQueueMatching != nil {
		a.settings.AutomaticQueueMatching = *update.AutomaticQueueMatching
	}
	if update.PlateMerging != nil && update.PlateMerging.AutomaticMerging != nil {
		a.settings.PlateMerging.AutomaticMerging = *update.PlateMerging.AutomaticMerging
	}
}

func (a *enableAPI) GroupMatching(_ context.Context, ids []string) (printago.GroupMatchingResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "group-matching")
	a.groupIDs = append(a.groupIDs, append([]string(nil), ids...))
	if a.statePath != "" {
		if state, err := smartqueue.LoadState(a.statePath); err == nil {
			a.prioritizedAtMatch = append([]string(nil), state.PrioritizedJobIDs...)
		}
	}
	if len(a.groupScript) > 0 {
		next := a.groupScript[0]
		a.groupScript = a.groupScript[1:]
		if next.err != nil {
			return printago.GroupMatchingResult{}, next.err
		}
		return next.result, nil
	}
	if a.groupErr != nil {
		return printago.GroupMatchingResult{}, a.groupErr
	}
	return a.groups, nil
}

func (a *enableAPI) MatchingTroubleshoot(_ context.Context, id string) (printago.MatchingTroubleshootResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "troubleshoot")
	a.troubleIDs = append(a.troubleIDs, id)
	if a.troubleErr != nil {
		return printago.MatchingTroubleshootResult{}, a.troubleErr
	}
	return a.trouble, nil
}

func (a *enableAPI) RunQueue(ctx context.Context) error {
	a.mu.Lock()
	a.noteDeadlineLocked(ctx, "run-queue")
	a.calls = append(a.calls, "run-queue")
	a.runCalls++
	err := a.runErr
	hook := a.duringRun
	a.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (a *enableAPI) noteDeadlineLocked(ctx context.Context, call string) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return
	}
	a.deadlines = append(a.deadlines, observedDeadline{call: call, deadline: deadline, at: time.Now()})
}

func (a *enableAPI) writeJobTagsLocked(id string, tags map[string]string) {
	for i := range a.jobs {
		if a.jobs[i].ID != id {
			continue
		}
		a.jobs[i].RequiredPrinterTags = maps.Clone(tags)
		return
	}
}

func (a *enableAPI) addRemoveUserTagsLocked(id string, add, remove []string) {
	for i := range a.jobs {
		if a.jobs[i].ID != id {
			continue
		}
		tags := maps.Clone(a.jobs[i].RequiredPrinterTags)
		if tags == nil {
			tags = map[string]string{}
		}
		list := splitUserTags(tags["user.tags"])
		for _, name := range remove {
			list = withoutString(list, name)
		}
		for _, name := range add {
			if !slices.Contains(list, name) {
				list = append(list, name)
			}
		}
		if len(list) == 0 {
			delete(tags, "user.tags")
		} else {
			tags["user.tags"] = "&=" + strings.Join(list, "|")
		}
		a.jobs[i].RequiredPrinterTags = tags
		return
	}
}

func splitUserTags(raw string) []string {
	raw = strings.TrimPrefix(raw, "&=")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "|")
}

func withoutString(list []string, drop string) []string {
	kept := make([]string, 0, len(list))
	for _, item := range list {
		if item != drop {
			kept = append(kept, item)
		}
	}
	return kept
}

func TestStartupMissingStateFileDoesNotCallPrintago(t *testing.T) {
	api := &enableAPI{}
	api.setOlderWins()
	path := filepath.Join(t.TempDir(), "missing", "smart-queue.json")
	sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: 30 * time.Minute, StateFile: path})

	if err := sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	snap := sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != "" {
		t.Fatalf("Snapshot() = %+v, want a disabled plan with no error", snap)
	}
	assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	assertRow(t, snap, "young", smartqueue.Row{Status: smartqueue.StatusWaiting})
	assertPollReads(t, api)
	assertNoPrintagoWrites(t, api)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("state file stat err = %v, want not exist", err)
	}
}

func TestShutdownDoesNotDisable(t *testing.T) {
	api := &enableAPI{}
	api.setOlderWins()
	api.jobsSeen = make(chan struct{})
	path := filepath.Join(t.TempDir(), "missing", "smart-queue.json")
	sched := smartqueue.NewScheduler(api, smartqueue.Config{
		HalfLife:     time.Hour,
		PollInterval: time.Hour,
		StateFile:    path,
	})

	err := cancelAfterPollStarts(t, sched, api.jobsSeen)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	assertNoJobOrSettingsPatches(t, api)
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("state file stat err = %v, want not exist", statErr)
	}
}

func TestRestartResumesEnabled(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	if len(env.api.updates) != 1 {
		t.Fatalf("settings patches = %d, want 1", len(env.api.updates))
	}
	assertMatchingPaused(t, env.api.updates[0])
	assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
		"old": {"filament.type": "PLA", "printer.id": "p1"},
	})
	assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"young"}, add: []string{"buddy-hold"}})
	assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
	assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
}

func cancelAfterPollStarts(t *testing.T, sched *smartqueue.Scheduler, started <-chan struct{}) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- sched.Run(ctx)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("poll did not start")
	}
	cancel()
	select {
	case err := <-errCh:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	return nil
}

func TestIncompatibleJobIsParkedWhenEnabled(t *testing.T) {
	codes := []string{
		"material-match",
		"profiles-configured",
		"slots-loaded",
		"routing-rules",
		"filament-profiles",
		"bed-fits",
	}
	for _, code := range codes {
		t.Run(code, func(t *testing.T) {
			env := newEnableEnv(t)
			saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
			env.api.setSingleJob("job-1", false, code)
			env.api.groups.Groups[0].Printers[0].Compatible = true

			if err := env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("Poll() error = %v", err)
			}

			snap := env.sched.Snapshot()
			assertEnabled(t, snap)
			if snap.Err != "" {
				t.Fatalf("Err = %q, want empty", snap.Err)
			}
			assertRow(t, snap, "job-1", smartqueue.Row{Status: smartqueue.StatusIncompatible})
			assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"job-1"}, add: []string{"buddy-hold"}})
			if len(env.api.tagPatches) != 0 {
				t.Fatalf("tag patches = %#v, want the park tag on the batch route", env.api.tagPatches)
			}
			if env.api.runCalls != 0 {
				t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
			}
			assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
			assertMatchingPaused(t, env.api.updates[0])
		})
	}
}

func TestNewJobChangesAssignment(t *testing.T) {
	t.Run("switch off does not patch", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("old", true, "")

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertRow(t, env.sched.Snapshot(), "old", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})

		env.api.jobs = []printago.PrintJob{pendingJob("old", time.Hour), pendingJob("older", 3*time.Hour)}
		env.api.groups = oneGroup("older", []string{"older", "old"}, "p1", true, "")
		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		if snap.Enabled {
			t.Fatal("Snapshot enabled, want off")
		}
		assertRow(t, snap, "older", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
		assertNoPrintagoWrites(t, env.api)
	})

	t.Run("switch on reserves before run", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.setSingleJob("old", true, "ready")

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		env.api.jobs = []printago.PrintJob{pendingJob("old", time.Hour), pendingJob("older", 3*time.Hour)}
		env.api.groups = oneGroup("older", []string{"older", "old"}, "p1", true, "")
		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertRow(t, snap, "older", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
		if len(env.api.tagPatches) == 0 {
			t.Fatal("reservation was not written")
		}
		assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
	})
}

func assertRetryFlags(t *testing.T, logs string, want []bool) {
	t.Helper()
	var retries []bool
	for line := range strings.Lines(logs) {
		if strings.Contains(line, "printago: request") {
			retries = append(retries, strings.Contains(line, "retry=true"))
		}
	}
	if !slices.Equal(retries, want) {
		t.Fatalf("retry flags %v, want %v\n%s", retries, want, logs)
	}
}

type loggedPatchAPI struct {
	*enableAPI
	client *printago.Client
}

func (a loggedPatchAPI) UpdateStoreSettings(ctx context.Context, update printago.StoreSettingsUpdate) error {
	return a.client.UpdateStoreSettings(ctx, update)
}

func (a loggedPatchAPI) SetPrintJobUserTags(ctx context.Context, ids, add, remove []string) error {
	return a.client.SetPrintJobUserTags(ctx, ids, add, remove)
}

func TestPatchRequestRetryLog(t *testing.T) {
	for _, scenario := range []string{"pause", "restore", "split", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)

			attempt := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt++
				if scenario == "split" && attempt <= 2 {
					w.WriteHeader(http.StatusConflict)
				} else if attempt == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer server.Close()
			env := newEnableEnv(t)
			api := loggedPatchAPI{env.api, printago.NewClientWithBaseURL("", "", server.URL)}
			sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path, PollInterval: time.Hour})
			want := []bool{false, true}
			if scenario == "pause" {
				want = append(want, false) // The following tag write is new.
			}
			switch scenario {
			case "split":
				env.api.jobs = []printago.PrintJob{holdJob("a", time.Hour), holdJob("b", time.Hour), holdJob("c", time.Hour), holdJob("d", time.Hour)}
				env.api.groups = oneGroup("a", []string{"a", "b", "c", "d"}, "p1", true, "")
				want = []bool{false, true, true, true, true}
			case "cleanup":
				env.api.jobs = []printago.PrintJob{holdJob("a", time.Hour)}
				env.api.groups = oneGroup("a", []string{"a"}, "p1", true, "")
				if err := sched.Poll(t.Context()); err == nil {
					t.Fatal("expected failed cleanup")
				}
			default:
				saveSchedulerState(t, env.path, smartqueue.State{Enabled: scenario == "pause", HasMergingSnapshot: true})
				if err := sched.Poll(t.Context()); err == nil {
					t.Fatal("expected failed settings patch")
				}
			}
			if err := sched.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if scenario == "cleanup" {
				// The fixture still reports the hold after a successful cleanup.
				if err := sched.Poll(t.Context()); err != nil {
					t.Fatal(err)
				}
				want = append(want, false)
			}
			assertRetryFlags(t, logs.String(), want)
		})
	}
}

type loggedDispatchAPI struct {
	*enableAPI
	client *printago.Client
}

func (a loggedDispatchAPI) RunQueue(ctx context.Context) error {
	return a.client.RunQueue(ctx)
}

func (a loggedDispatchAPI) UpdatePrintJobTags(ctx context.Context, id string, tags map[string]string) error {
	if err := a.client.UpdatePrintJobTags(ctx, id, tags); err != nil {
		return err
	}
	return a.enableAPI.UpdatePrintJobTags(ctx, id, tags)
}

func TestPinRetryLogStopsAtFirstUnattemptedPin(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	first := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.jobs = []printago.PrintJob{pinnedHoldJob("a", 2*time.Hour, "old"), pinnedHoldJob("b", time.Hour, "old")}
	env.api.groups = oneGroup("a", []string{"a", "b"}, "p1", true, "ready")
	api := loggedDispatchAPI{env.api, printago.NewClientWithBaseURL("", "", server.URL)}
	sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path, PollInterval: time.Hour})
	if err := sched.Poll(t.Context()); err == nil {
		t.Fatal("expected failed first pin")
	}
	if err := sched.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRetryFlags(t, logs.String(), []bool{false, true, false})
}

func TestDispatchRequestRetryLog(t *testing.T) {
	for _, scenario := range []string{"ready change", "tag retry"} {
		t.Run(scenario, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)

			failTag := scenario == "tag retry"
			failRun := true
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch && failTag {
					failTag = false
					w.WriteHeader(http.StatusServiceUnavailable)
				} else if r.Method == http.MethodPost && failRun {
					failRun = false
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer server.Close()
			env := newEnableEnv(t)
			saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
			env.api.setSingleJob("job-1", true, "ready")
			api := loggedDispatchAPI{env.api, printago.NewClientWithBaseURL("", "", server.URL)}
			sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path, PollInterval: time.Hour})
			if err := sched.Poll(t.Context()); (err != nil) != (scenario == "tag retry") {
				t.Fatalf("initial poll: %v", err)
			}
			env.api.groups = oneGroup("job-1", []string{"job-1"}, "p1", true, "")
			if err := sched.Poll(t.Context()); err == nil {
				t.Fatal("expected failed dispatch")
			}
			if err := sched.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := []bool{false, false, true}
			if scenario == "tag retry" {
				want = []bool{false, true, false, true}
			}
			assertRetryFlags(t, logs.String(), want)
		})
	}
}

func TestReadyChangeRunsQueueWithoutRecompute(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "ready")

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	if env.api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0 before the printer is ready", env.api.runCalls)
	}

	env.api.groups = oneGroup("job-1", []string{"job-1"}, "p1", true, "")
	env.api.printers[0].Name = "Beta"
	env.api.resetCalls()

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
	assertNoJobOrSettingsPatches(t, env.api)
}

func TestApplyFailureKeepsPublishedPlan(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "")

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	before := env.sched.Snapshot()

	env.api.jobs = []printago.PrintJob{pendingJob("job-1", time.Hour), pendingJob("job-2", 3*time.Hour)}
	env.api.groups = oneGroup("job-2", []string{"job-2", "job-1"}, "p1", true, "")
	env.api.tagErr = errors.New("tag patch")
	env.api.resetCalls()

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.tagErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.tagErr)
	}
	failed := env.sched.Snapshot()
	if failed.Err != err.Error() {
		t.Fatalf("Err = %q, want %q", failed.Err, err.Error())
	}
	if !maps.Equal(before.Rows, failed.Rows) {
		t.Fatalf("rows = %#v, want %#v", failed.Rows, before.Rows)
	}
	if env.api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
	}

	env.api.tagErr = nil
	env.api.printers[0].Name = "Beta"
	env.api.resetCalls()

	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	snap := env.sched.Snapshot()
	if snap.Err != "" {
		t.Fatalf("Err = %q, want empty", snap.Err)
	}
	assertRow(t, snap, "job-2", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, snap, "job-1", smartqueue.Row{Status: smartqueue.StatusWaiting})
	if len(env.api.tagPatches) == 0 {
		t.Fatal("reservation diff was not retried")
	}
	if slices.Contains(env.api.calls, "patch-settings") {
		t.Fatalf("calls = %v, want no settings patch", env.api.calls)
	}
	assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
}

func TestPollUnchangedSignatureDoesNoPrintagoWork(t *testing.T) {
	t.Run("switch off", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", true, "")
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertPollReads(t, env.api)
		assertNoPrintagoWrites(t, env.api)
	})

	t.Run("switch on", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.setSingleJob("job-1", true, "ready")
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		assertPollReads(t, env.api)
		assertNoPrintagoWrites(t, env.api)
	})
}

func TestPollSettingsRetryContinuesIntoReserveAndRun(t *testing.T) {
	env := newEnableEnv(t)
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if len(env.api.tagPatches) != 0 || len(env.api.userTags) != 0 || len(env.api.updates) != 0 || env.api.runCalls != 0 {
		t.Fatalf("while off: tags %#v user %#v settings %#v runs %d", env.api.tagPatches, env.api.userTags, env.api.updates, env.api.runCalls)
	}

	env.api.updateErr = errors.New("patch settings")
	err := env.sched.Enable(context.Background())
	if !errors.Is(err, env.api.updateErr) {
		t.Fatalf("Enable() error = %v, want %v", err, env.api.updateErr)
	}
	if len(env.api.tagPatches) != 0 || len(env.api.userTags) != 0 || env.api.runCalls != 0 {
		t.Fatalf("after failed settings patch: tags %#v user %#v runs %d, want none", env.api.tagPatches, env.api.userTags, env.api.runCalls)
	}

	env.api.updateErr = nil
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	if len(env.api.updates) != 1 {
		t.Fatalf("settings patches = %d, want 1", len(env.api.updates))
	}
	assertMatchingPaused(t, env.api.updates[0])
	assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
		"old": {"filament.type": "PLA", "printer.id": "p1"},
	})
	assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"young"}, add: []string{"buddy-hold"}})
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
	assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
	assertCallOrder(t, env.api.calls, "set-user-tags", "update-tags")
	assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
	assertRow(t, env.sched.Snapshot(), "old", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, env.sched.Snapshot(), "young", smartqueue.Row{Status: smartqueue.StatusWaiting})
}

func TestPollPatchesSettingsBeforeRetryWhenSignaturesMatch(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "ready")
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	env.api.jobs = []printago.PrintJob{pendingJob("job-1", time.Hour), pendingJob("job-2", 3*time.Hour)}
	env.api.groups = oneGroup("job-2", []string{"job-2", "job-1"}, "p1", true, "")
	env.api.tagErr = errors.New("tag patch")
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); !errors.Is(err, env.api.tagErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.tagErr)
	}

	env.api.updateErr = errors.New("patch settings")
	env.api.resetCalls()
	if err := env.sched.Enable(context.Background()); !errors.Is(err, env.api.updateErr) {
		t.Fatalf("Enable() error = %v, want %v", err, env.api.updateErr)
	}

	env.api.updateErr = nil
	env.api.tagErr = nil
	env.api.printers[0].Name = "Beta"
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	assertCallOrder(t, env.api.calls, "patch-settings", "update-tags")
	assertMatchingPaused(t, env.api.updates[0])
	assertRow(t, env.sched.Snapshot(), "job-2", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	if slices.Contains(env.api.calls, "run-queue") && slices.Index(env.api.calls, "update-tags") > slices.Index(env.api.calls, "run-queue") {
		t.Fatalf("calls = %v, want reservations before queue run", env.api.calls)
	}
}

func TestPollReadErrorKeepsPublishedPlan(t *testing.T) {
	t.Run("first jobs error publishes enabled without rows", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.jobsErr = errors.New("jobs")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.jobsErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.jobsErr)
		}
		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		if snap.Err != err.Error() || len(snap.Rows) != 0 {
			t.Fatalf("Snapshot() = %+v, want enabled with the jobs error and no rows", snap)
		}
		assertNoPrintagoWrites(t, env.api)
	})

	cases := []struct {
		name string
		set  func(*enableAPI)
	}{
		{name: "jobs", set: func(api *enableAPI) { api.jobsErr = errors.New("jobs") }},
		{name: "printers", set: func(api *enableAPI) { api.printersErr = errors.New("printers") }},
		{name: "slots", set: func(api *enableAPI) { api.slotsErr = errors.New("slots") }},
		{name: "group matching", set: func(api *enableAPI) { api.groupErr = errors.New("matching") }},
		{name: "troubleshoot", set: func(api *enableAPI) {
			api.setSingleJob("job-1", false, "tags-match")
			api.troubleErr = errors.New("troubleshoot")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnableEnv(t)
			saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
			env.api.setSingleJob("job-1", true, "")
			if err := env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("Poll() error = %v", err)
			}
			before := env.sched.Snapshot()
			env.api.resetCalls()
			tc.set(env.api)

			err := env.sched.Poll(context.Background())
			if err == nil {
				t.Fatal("Poll() error = nil, want a read error")
			}
			snap := env.sched.Snapshot()
			if snap.Err != err.Error() {
				t.Fatalf("Err = %q, want %q", snap.Err, err.Error())
			}
			if !maps.Equal(before.Rows, snap.Rows) || snap.Enabled != before.Enabled {
				t.Fatalf("snapshot = %+v, want rows %#v enabled %v", snap, before.Rows, before.Enabled)
			}
			assertNoPrintagoWrites(t, env.api)
		})
	}
}

func TestPollNotLoadedSkipsPublish(t *testing.T) {
	cases := []struct {
		name string
		set  func(*enableAPI)
	}{
		{name: "print jobs", set: func(api *enableAPI) { api.jobsErr = printago.ErrPrintJobsNotLoaded }},
		{name: "printers", set: func(api *enableAPI) { api.printersErr = printago.ErrPrintersNotLoaded }},
		{name: "printer slots", set: func(api *enableAPI) { api.slotsErr = printago.ErrPrinterSlotsNotLoaded }},
		{name: "materials", set: func(api *enableAPI) { api.jobsErr = printago.ErrMaterialsNotLoaded }},
		{name: "material variants", set: func(api *enableAPI) { api.jobsErr = printago.ErrMaterialVariantsNotLoaded }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("no previous plan", func(t *testing.T) {
				env := newEnableEnv(t)
				tc.set(env.api)

				if err := env.sched.Poll(context.Background()); err != nil {
					t.Fatalf("Poll() error = %v, want nil", err)
				}
				if snap := env.sched.Snapshot(); snap != nil {
					t.Fatalf("Snapshot() = %+v, want nil", snap)
				}
			})

			t.Run("keeps the previous plan", func(t *testing.T) {
				env := newEnableEnv(t)
				if err := env.sched.Poll(context.Background()); err != nil {
					t.Fatalf("Poll() error = %v", err)
				}
				before := env.sched.Snapshot()
				tc.set(env.api)

				if err := env.sched.Poll(context.Background()); err != nil {
					t.Fatalf("Poll() error = %v, want nil", err)
				}
				snap := env.sched.Snapshot()
				if snap == nil || before == nil || snap.Enabled != before.Enabled || snap.Err != before.Err || !maps.Equal(snap.Rows, before.Rows) {
					t.Fatalf("Snapshot() = %+v, want unchanged %+v", snap, before)
				}
			})
		})
	}

	t.Run("rest error still publishes", func(t *testing.T) {
		env := newEnableEnv(t)
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		before := env.sched.Snapshot()
		env.api.jobsErr = errors.New("jobs")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.jobsErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.jobsErr)
		}
		snap := env.sched.Snapshot()
		if snap == nil || snap.Err != "jobs" || !maps.Equal(before.Rows, snap.Rows) {
			t.Fatalf("Snapshot() = %+v, want the jobs error and rows %#v", snap, before.Rows)
		}
	})
}

func TestPollEmptyPendingPublishesNoRows(t *testing.T) {
	t.Run("switch on does not patch jobs", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.jobs = nil
		env.api.groups = printago.GroupMatchingResult{}

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}

		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		if len(snap.Rows) != 0 || snap.Err != "" {
			t.Fatalf("snapshot = %+v, want no rows and no error", snap)
		}
		if len(env.api.tagPatches) != 0 || env.api.runCalls != 0 {
			t.Fatalf("tag patches = %#v, runs = %d, want none", env.api.tagPatches, env.api.runCalls)
		}
		assertMatchingPaused(t, env.api.updates[0])
	})

	t.Run("switch off", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.jobs = nil
		env.api.groups = printago.GroupMatchingResult{}

		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		snap := env.sched.Snapshot()
		if snap == nil || snap.Enabled || len(snap.Rows) != 0 || snap.Err != "" {
			t.Fatalf("snapshot = %+v, want disabled with no rows", snap)
		}
		assertNoPrintagoWrites(t, env.api)
	})
}

func TestPollDropsPrioritizeIDsMissingFromPending(t *testing.T) {
	env := newEnableEnv(t)
	parent := "plate"
	child := pendingJob("child", time.Hour)
	child.ParentJobID = &parent
	saveSchedulerState(t, env.path, smartqueue.State{
		PrioritizedJobIDs: []string{"gone", "keep", "child"},
	})
	env.api.jobs = []printago.PrintJob{pendingJob("keep", time.Hour), child}
	env.api.groupErr = errors.New("matching")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.groupErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.groupErr)
	}
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != err.Error() || len(snap.Rows) != 0 {
		t.Fatalf("Snapshot() = %+v, want disabled with the matching error and no rows", snap)
	}
	assertState(t, env.path, smartqueue.State{PrioritizedJobIDs: []string{"keep", "child"}})
	if !slices.Equal(env.api.prioritizedAtMatch, []string{"keep", "child"}) {
		t.Fatalf("prioritized ids at matching = %#v, want [keep child]", env.api.prioritizedAtMatch)
	}
	assertCallOrder(t, env.api.calls, "get-jobs", "group-matching")
	assertNoPrintagoWrites(t, env.api)
}

func TestPollTruncationRetriesMissingJobIDs(t *testing.T) {
	env := newEnableEnv(t)
	env.api.printers = []printago.Printer{{ID: "p1", Name: "Alpha"}}
	env.api.jobs = []printago.PrintJob{pendingJob("a", time.Hour), pendingJob("b", 3*time.Hour)}
	env.api.groupScript = []scriptedMatch{
		{result: printago.GroupMatchingResult{
			Truncated: true,
			Groups: []printago.MatchGroup{{
				RepresentativePrintJobID: "a",
				MemberPrintJobIDs:        []string{"a"},
				Printers: []printago.MatchPrinterVerdict{{
					PrinterID: "p1",
					Matched:   true,
				}},
			}},
		}},
		{result: printago.GroupMatchingResult{
			Groups: []printago.MatchGroup{{
				RepresentativePrintJobID: "b",
				MemberPrintJobIDs:        []string{"b"},
				Printers: []printago.MatchPrinterVerdict{{
					PrinterID: "p1",
					Matched:   true,
				}},
			}},
		}},
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	if len(env.api.groupIDs) != 2 ||
		!slices.Equal(env.api.groupIDs[0], []string{"a", "b"}) ||
		!slices.Equal(env.api.groupIDs[1], []string{"b"}) {
		t.Fatalf("group matching ids = %#v, want [a b] then [b]", env.api.groupIDs)
	}
	snap := env.sched.Snapshot()
	assertRow(t, snap, "b", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, snap, "a", smartqueue.Row{Status: smartqueue.StatusWaiting})
	assertNoPrintagoWrites(t, env.api)
}

func TestPollNamedTruncationKeepsPublishedPlan(t *testing.T) {
	t.Run("keeps the published plan", func(t *testing.T) {
		env := newEnableEnv(t)
		env.api.setSingleJob("job-1", true, "")
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		before := env.sched.Snapshot()

		env.api.jobs = []printago.PrintJob{pendingJob("job-1", time.Hour), pendingJob("job-2", time.Hour)}
		env.api.groupScript = []scriptedMatch{
			{result: printago.GroupMatchingResult{
				Truncated: true,
				Groups: []printago.MatchGroup{{
					RepresentativePrintJobID: "job-1",
					MemberPrintJobIDs:        []string{"job-1"},
					Printers:                 []printago.MatchPrinterVerdict{{PrinterID: "p1", Matched: true}},
				}},
			}},
			{result: printago.GroupMatchingResult{
				Truncated: true,
				Groups: []printago.MatchGroup{{
					RepresentativePrintJobID: "job-2",
					MemberPrintJobIDs:        []string{"job-2"},
					Printers:                 []printago.MatchPrinterVerdict{{PrinterID: "p1", Matched: true}},
				}},
			}},
		}
		env.api.resetCalls()
		env.api.groupIDs = nil

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("Poll() error = %v, want truncation", err)
		}
		snap := env.sched.Snapshot()
		if snap.Err != err.Error() || !maps.Equal(before.Rows, snap.Rows) {
			t.Fatalf("snapshot = %+v, want err and rows %#v", snap, before.Rows)
		}
		if len(env.api.groupIDs) != 2 || !slices.Equal(env.api.groupIDs[1], []string{"job-2"}) {
			t.Fatalf("group matching ids = %#v, want a named retry for job-2", env.api.groupIDs)
		}
		assertNoPrintagoWrites(t, env.api)
	})

	t.Run("publishes enabled without rows", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.setSingleJob("job-1", true, "")
		env.api.groupScript = []scriptedMatch{
			{result: printago.GroupMatchingResult{Truncated: true}},
			{result: printago.GroupMatchingResult{Truncated: true}},
		}

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("Poll() error = %v, want truncation", err)
		}
		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		if snap.Err != err.Error() || len(snap.Rows) != 0 {
			t.Fatalf("Snapshot() = %+v, want enabled with the truncation error and no rows", snap)
		}
		assertSettingsBeforeTags(t, env.api.calls)
		assertMatchingPaused(t, env.api.updates[0])
		assertNoTagOrQueue(t, env.api.calls)
	})
}

func TestPollMissingFileFetchErrorPublishesDisabledPlan(t *testing.T) {
	api := &enableAPI{}
	api.setOlderWins()
	api.jobsErr = errors.New("jobs")
	path := filepath.Join(t.TempDir(), "missing", "smart-queue.json")
	sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Minute, StateFile: path})

	err := sched.Poll(context.Background())
	if !errors.Is(err, api.jobsErr) {
		t.Fatalf("Poll() error = %v, want %v", err, api.jobsErr)
	}
	snap := sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != err.Error() || len(snap.Rows) != 0 {
		t.Fatalf("Snapshot() = %+v, want disabled with the jobs error and no rows", snap)
	}
	assertNoPrintagoWrites(t, api)
}

func TestPollUndecodableStateFilePublishesError(t *testing.T) {
	api := &enableAPI{}
	api.setOlderWins()
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if writeErr := os.WriteFile(path, []byte("{"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Minute, StateFile: path})

	err := sched.Poll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decode state file") {
		t.Fatalf("Poll() error = %v, want a decode error", err)
	}
	snap := sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != err.Error() || len(snap.Rows) != 0 {
		t.Fatalf("Snapshot() = %+v, want disabled with the decode error and no rows", snap)
	}
	assertNoPrintagoWrites(t, api)
}

func TestSchedulerSetPlanListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if writeErr := os.WriteFile(path, []byte("{"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	sched := smartqueue.NewScheduler(nil, smartqueue.Config{
		PollInterval: time.Hour,
		StateFile:    path,
	})
	var got *smartqueue.Plan
	sched.SetPlanListener(func(plan *smartqueue.Plan) {
		got = plan
	})

	err := sched.Poll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decode state file") {
		t.Fatalf("Poll() error = %v, want a decode error", err)
	}
	if got == nil || got.Err != err.Error() {
		t.Fatalf("listener plan = %#v, want err %v", got, err)
	}
	snap := sched.Snapshot()
	if snap == nil || snap.Err != got.Err {
		t.Fatalf("Snapshot() = %#v, listener saw %#v", snap, got)
	}
}

func TestPollDisabledFileFetchErrorPublishesSwitch(t *testing.T) {
	env := newEnableEnv(t)
	env.api.jobsErr = errors.New("jobs")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.jobsErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.jobsErr)
	}
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != err.Error() || len(snap.Rows) != 0 {
		t.Fatalf("Snapshot() = %+v, want disabled with the jobs error and no rows", snap)
	}
	assertNoPrintagoWrites(t, env.api)
}

func TestPollReservationFailurePublishesEnabledWithoutRows(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
	env.api.setSingleJob("job-1", true, "")
	env.api.tagErr = errors.New("tag patch")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.tagErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.tagErr)
	}
	snap := env.sched.Snapshot()
	assertEnabled(t, snap)
	if snap.Err != err.Error() || len(snap.Rows) != 0 {
		t.Fatalf("Snapshot() = %+v, want enabled with the reservation error and no rows", snap)
	}
	if env.api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
	}

	env.api.tagErr = nil
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	retried := env.sched.Snapshot()
	assertEnabled(t, retried)
	if retried.Err != "" {
		t.Fatalf("Err = %q, want empty after the retry", retried.Err)
	}
	assertRow(t, retried, "job-1", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
}

func TestPollRunQueueFailurePublishesAndRetries(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "ready")
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	env.api.jobs = []printago.PrintJob{pendingJob("job-1", time.Hour), pendingJob("job-2", 3*time.Hour)}
	env.api.groups = oneGroup("job-2", []string{"job-2", "job-1"}, "p1", true, "")
	env.api.printers[0].Name = "Beta"
	env.api.runErr = errors.New("queue run failed")
	env.api.resetCalls()

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.runErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.runErr)
	}
	failed := env.sched.Snapshot()
	if failed.Err != err.Error() {
		t.Fatalf("Err = %q, want %q", failed.Err, err.Error())
	}
	assertRow(t, failed, "job-2", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, failed, "job-1", smartqueue.Row{Status: smartqueue.StatusWaiting})

	env.api.runErr = nil
	env.api.printers[0].Name = "Gamma"
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	snap := env.sched.Snapshot()
	if snap.Err != "" {
		t.Fatalf("Err = %q, want empty", snap.Err)
	}
	assertRow(t, snap, "job-2", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 1,
	})
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}
	assertNoJobOrSettingsPatches(t, env.api)
}

func TestPollUserTagsStopsReservation(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "ready")
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	before := env.sched.Snapshot()

	env.api.jobs[0].RequiredPrinterTags = map[string]string{
		"filament.type": "PLA",
		"user.tags":     "not-an-and-list",
	}
	env.api.resetCalls()

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, smartqueue.ErrUserTags) {
		t.Fatalf("Poll() error = %v, want ErrUserTags", err)
	}
	failed := env.sched.Snapshot()
	if failed.Err != err.Error() || !maps.Equal(before.Rows, failed.Rows) {
		t.Fatalf("snapshot = %+v, want err and rows %#v", failed, before.Rows)
	}
	if len(env.api.tagPatches) != 0 || env.api.runCalls != 0 {
		t.Fatalf("patches = %#v, runs = %d, want no patch and no queue run", env.api.tagPatches, env.api.runCalls)
	}

	env.api.resetCalls()
	err = env.sched.Poll(context.Background())
	if !errors.Is(err, smartqueue.ErrUserTags) {
		t.Fatalf("Poll() error = %v, want ErrUserTags again", err)
	}
	if !maps.Equal(before.Rows, env.sched.Snapshot().Rows) {
		t.Fatalf("rows = %#v, want %#v", env.sched.Snapshot().Rows, before.Rows)
	}
}

func TestPollSkipsMergedAndUnreadable(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	parent := "plate"
	child := pendingJob("child", time.Hour)
	child.ParentJobID = &parent
	child.RequiredPrinterTags = map[string]string{"filament.type": "PLA", "printer.id": "p-old", "user.tags": "&=buddy-hold"}
	unreadable := pendingJob("bad", time.Hour)
	unreadable.CreatedAt = "not-a-time"
	unreadable.RequiredPrinterTags = map[string]string{"filament.type": "PLA", "printer.id": "p-old"}
	env.api.jobs = []printago.PrintJob{
		pendingJob("job-1", time.Hour),
		child,
		unreadable,
	}
	env.api.groups = oneGroup("job-1", []string{"job-1", "child", "bad"}, "p1", true, "")

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	snap := env.sched.Snapshot()
	assertRow(t, snap, "job-1", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, snap, "child", smartqueue.Row{Status: smartqueue.StatusMerged})
	assertRow(t, snap, "bad", smartqueue.Row{Status: smartqueue.StatusUnreadable})
	assertPatchIDs(t, env.api.tagPatches, "job-1")
}

func TestPollSlotChangeRecomputes(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.setSingleJob("job-1", true, "")
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}

	env.api.slots = []printago.PrinterSlot{{PrinterID: "p1"}}
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1 after a slot change", env.api.runCalls)
	}

	env.api.printers[0].Tags = []string{"bambu"}
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1 after a printer tag change", env.api.runCalls)
	}
}

func TestPrioritizeBeatsOlderNormalJob(t *testing.T) {
	env := newEnableEnv(t)

	if err := env.sched.Prioritize(context.Background(), "young"); err != nil {
		t.Fatalf("Prioritize() error = %v", err)
	}

	snap := env.sched.Snapshot()
	assertRow(t, snap, "young", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
	assertState(t, env.path, smartqueue.State{PrioritizedJobIDs: []string{"keep", "young"}})
	if snap.Enabled || snap.Err != "" {
		t.Fatalf("Snapshot() = %+v, want the switch off and no error", snap)
	}
}

func TestPrioritizeLowDoesNotBeatNormal(t *testing.T) {
	env := newEnableEnv(t)
	normal := pendingJob("normal", time.Hour)
	low := pendingJob("low", 2*time.Hour)
	low.Priority = smartqueue.LowPriority
	env.api.jobs = []printago.PrintJob{normal, low}
	env.api.groups = oneGroup("normal", []string{"normal", "low"}, "p1", true, "")

	if err := env.sched.Prioritize(context.Background(), "low"); err != nil {
		t.Fatalf("Prioritize() error = %v", err)
	}

	snap := env.sched.Snapshot()
	assertRow(t, snap, "normal", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	assertRow(t, snap, "low", smartqueue.Row{Status: smartqueue.StatusWaiting})
	assertState(t, env.path, smartqueue.State{PrioritizedJobIDs: []string{"keep", "low"}})
	for _, job := range env.api.jobs {
		if job.ID == "low" && job.Priority != smartqueue.LowPriority {
			t.Fatalf("low priority = %d, want %d", job.Priority, smartqueue.LowPriority)
		}
	}
}

func TestPrioritizeWhileOffMovesToFrontOnce(t *testing.T) {
	env := newEnableEnv(t)

	if err := env.sched.Prioritize(context.Background(), "young"); err != nil {
		t.Fatalf("Prioritize() error = %v", err)
	}
	if !slices.Equal(env.api.moved, []string{"young"}) {
		t.Fatalf("move-to-front = %#v, want [young]", env.api.moved)
	}
	if slices.Contains(env.api.calls, "update-tags") || slices.Contains(env.api.calls, "run-queue") {
		t.Fatalf("calls = %v, want no job tag patch and no queue run", env.api.calls)
	}
	assertCallOrder(t, env.api.calls, "move-to-front", "group-matching")
	if !slices.Equal(env.api.stateAtMove.PrioritizedJobIDs, []string{"keep", "young"}) {
		t.Fatalf("state at move-to-front = %+v, want young saved first", env.api.stateAtMove)
	}
	first := env.sched.Snapshot()
	assertRow(t, first, "young", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	calls := len(env.api.calls)

	if err := env.sched.Prioritize(context.Background(), "young"); err != nil {
		t.Fatalf("second Prioritize() error = %v", err)
	}
	second := env.sched.Snapshot()
	if second.Enabled != first.Enabled || second.Err != first.Err || !maps.Equal(first.Rows, second.Rows) {
		t.Fatalf("plan = %+v, want %+v", second, first)
	}
	if len(env.api.moved) != 1 || len(env.api.calls) != calls {
		t.Fatalf("calls = %v, moved = %#v, want no second move-to-front", env.api.calls, env.api.moved)
	}
	assertState(t, env.path, smartqueue.State{PrioritizedJobIDs: []string{"keep", "young"}})
}

func TestPrioritizeMoveToFrontFailureClearsTheMark(t *testing.T) {
	env := newEnableEnv(t)
	env.api.moveErr = errors.New("move failed")
	before := env.sched.Snapshot()

	err := env.sched.Prioritize(context.Background(), "young")
	if !errors.Is(err, env.api.moveErr) {
		t.Fatalf("Prioritize() error = %v, want %v", err, env.api.moveErr)
	}
	if !slices.Equal(env.api.moved, []string{"young"}) {
		t.Fatalf("move-to-front = %#v, want one call", env.api.moved)
	}
	if !slices.Equal(env.api.stateAtMove.PrioritizedJobIDs, []string{"keep", "young"}) {
		t.Fatalf("state at move-to-front = %+v, want the mark saved before the call", env.api.stateAtMove)
	}
	assertState(t, env.path, smartqueue.State{PrioritizedJobIDs: []string{"keep"}})
	after := env.sched.Snapshot()
	if (before == nil) != (after == nil) || (after != nil && !maps.Equal(before.Rows, after.Rows)) {
		t.Fatalf("Snapshot() = %+v, want %+v", after, before)
	}
	if slices.Contains(env.api.calls, "update-tags") {
		t.Fatalf("calls = %v, want no job tag patch", env.api.calls)
	}
}

func TestPrioritizeStateFileErrorDoesNotMoveToFront(t *testing.T) {
	api := &enableAPI{}
	api.setOlderWins()
	path := blockedStatePath(t)
	sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Hour, StateFile: path})

	err := sched.Prioritize(context.Background(), "young")
	if err == nil {
		t.Fatal("Prioritize() error = nil, want a state file error")
	}
	if len(api.moved) != 0 || slices.Contains(api.calls, "move-to-front") {
		t.Fatalf("calls = %v, want no move-to-front", api.calls)
	}
	if _, loadErr := smartqueue.LoadState(path); loadErr == nil {
		t.Fatal("LoadState() succeeded, want no state file")
	}
	if sched.Snapshot() != nil {
		t.Fatalf("Snapshot() = %+v, want nil", sched.Snapshot())
	}
}

func TestPrioritizeWhileOnDoesNotMoveToFront(t *testing.T) {
	t.Run("ready printer runs the queue", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.resetCalls()

		if err := env.sched.Prioritize(context.Background(), "young"); err != nil {
			t.Fatalf("Prioritize() error = %v", err)
		}

		if len(env.api.moved) != 0 || slices.Contains(env.api.calls, "move-to-front") {
			t.Fatalf("calls = %v, want no move-to-front", env.api.calls)
		}
		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "young", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
		if !slices.Equal(env.api.prioritizedAtReserve, []string{"young"}) {
			t.Fatalf("prioritized ids at reserve = %#v, want [young] before the tag patch", env.api.prioritizedAtReserve)
		}
		assertCallOrder(t, env.api.calls, "update-tags", "run-queue")
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			PrioritizedJobIDs:  []string{"young"},
		})

		env.api.printers[0].Name = "Beta"
		env.api.resetCalls()
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertRow(t, env.sched.Snapshot(), "young", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		if len(env.api.tagPatches) != 0 || env.api.runCalls != 0 || len(env.api.moved) != 0 {
			t.Fatalf("calls = %v, patches %#v, want an idle poll", env.api.calls, env.api.tagPatches)
		}
	})

	t.Run("printer that is not ready does not run the queue", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		env.api.setSingleJob("job-1", true, "ready")
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		env.api.resetCalls()

		if err := env.sched.Prioritize(context.Background(), "job-1"); err != nil {
			t.Fatalf("Prioritize() error = %v", err)
		}

		if len(env.api.moved) != 0 {
			t.Fatalf("move-to-front = %#v, want none", env.api.moved)
		}
		assertRow(t, env.sched.Snapshot(), "job-1", smartqueue.Row{
			PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
		})
		if env.api.runCalls != 0 {
			t.Fatalf("RunQueue calls = %d, want 0", env.api.runCalls)
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			PrioritizedJobIDs:  []string{"job-1"},
		})
	})
}

func TestPrioritizeReservationFailureKeepsPublishedPlan(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	before := env.sched.Snapshot()
	env.api.tagErr = errors.New("tag patch")
	env.api.resetCalls()

	err := env.sched.Prioritize(context.Background(), "young")
	if !errors.Is(err, env.api.tagErr) {
		t.Fatalf("Prioritize() error = %v, want %v", err, env.api.tagErr)
	}
	failed := env.sched.Snapshot()
	assertEnabled(t, failed)
	if failed.Err != err.Error() || !maps.Equal(before.Rows, failed.Rows) {
		t.Fatalf("snapshot = %+v, want err and rows %#v", failed, before.Rows)
	}
	if len(env.api.moved) != 0 || slices.Contains(env.api.calls, "move-to-front") {
		t.Fatalf("calls = %v, want no move-to-front", env.api.calls)
	}
	if !slices.Equal(env.api.prioritizedAtReserve, []string{"young"}) {
		t.Fatalf("prioritized ids at reserve = %#v, want [young]", env.api.prioritizedAtReserve)
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		PrioritizedJobIDs:  []string{"young"},
	})

	env.api.tagErr = nil
	env.api.printers[0].Name = "Beta"
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	snap := env.sched.Snapshot()
	if snap.Err != "" {
		t.Fatalf("Err = %q, want empty after the retry", snap.Err)
	}
	assertRow(t, snap, "young", smartqueue.Row{
		PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1,
	})
	assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
	if len(env.api.tagPatches) == 0 {
		t.Fatal("reservation diff was not retried")
	}
	if len(env.api.moved) != 0 {
		t.Fatalf("move-to-front = %#v, want none on the retry", env.api.moved)
	}
}

func saveSchedulerState(t *testing.T, path string, state smartqueue.State) {
	t.Helper()
	if err := smartqueue.SaveState(path, state); err != nil {
		t.Fatal(err)
	}
}

func TestSetHalfLife(t *testing.T) {
	env := newEnableEnv(t)
	if err := env.sched.SetHalfLife(context.Background(), "2h"); err != nil {
		t.Fatal(err)
	}
	state, err := smartqueue.LoadState(env.path)
	if err != nil {
		t.Fatal(err)
	}
	if state.HalfLife != "2h" || !slices.Equal(state.PrioritizedJobIDs, []string{"keep"}) {
		t.Fatalf("state = %+v, want half-life 2h and prioritized keep", state)
	}
	if env.sched.HalfLife() != "2h" {
		t.Fatalf("HalfLife() = %q, want 2h", env.sched.HalfLife())
	}
	if snap := env.sched.Snapshot(); snap == nil {
		t.Fatal("Snapshot() = nil, want a recomputed plan")
	}

	before := state
	for _, raw := range []string{"", "0", "-1s", "abc"} {
		err = env.sched.SetHalfLife(context.Background(), raw)
		if !errors.Is(err, smartqueue.ErrInvalidHalfLife) {
			t.Fatalf("SetHalfLife(%q) error = %v, want ErrInvalidHalfLife", raw, err)
		}
	}
	state, err = smartqueue.LoadState(env.path)
	if err != nil {
		t.Fatal(err)
	}
	if state.HalfLife != before.HalfLife || !slices.Equal(state.PrioritizedJobIDs, before.PrioritizedJobIDs) {
		t.Fatalf("state = %+v, want unchanged %+v", state, before)
	}
}

func assertNoTagOrQueue(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		switch call {
		case "update-tags", "set-user-tags", "run-queue":
			t.Fatalf("calls = %v, want no tag write and no queue run", calls)
		}
	}
}

func assertUserTags(t *testing.T, got []userTagCall, want userTagCall) {
	t.Helper()
	if len(got) != 1 ||
		!slices.Equal(got[0].ids, want.ids) ||
		!slices.Equal(got[0].add, want.add) ||
		!slices.Equal(got[0].remove, want.remove) {
		t.Fatalf("user tags = %+v, want %+v", got, want)
	}
}

func callsAfter(calls []string, marker string) []string {
	index := -1
	for i, call := range calls {
		if call == marker {
			index = i
		}
	}
	if index < 0 || index+1 >= len(calls) {
		return nil
	}
	return calls[index+1:]
}

func assertAboutTenSeconds(t *testing.T, got []observedDeadline, call string) {
	t.Helper()
	var found bool
	for _, item := range got {
		if item.call != call {
			continue
		}
		found = true
		budget := item.deadline.Sub(item.at)
		if budget < 9*time.Second || budget > 10*time.Second {
			t.Fatalf("%s deadline budget = %s, want 10s derived from the caller", call, budget)
		}
	}
	if !found {
		t.Fatalf("deadlines = %+v, want %s", got, call)
	}
}

func TestReconcileOffPublishesBeforeClears(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	env.api.jobs = []printago.PrintJob{
		taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p-old"}),
		taggedJob("parked", map[string]string{"filament.type": "PLA", "user.tags": "&=buddy-hold"}),
	}
	env.api.groups = oneGroup("pinned", []string{"pinned", "parked"}, "p1", true, "")
	if err := env.sched.Disable(context.Background()); err != nil {
		t.Fatalf("Disable() error = %v", err)
	}
	env.api.resetCalls()
	env.api.duringTag = func() {
		snap := env.sched.Snapshot()
		if snap == nil || snap.Enabled {
			t.Errorf("plan during clear = %+v, want the off plan already published", snap)
		}
		if snap == nil {
			return
		}
		if _, ok := snap.Rows["pinned"]; !ok {
			t.Errorf("rows during clear = %#v, want the off plan", snap.Rows)
		}
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if env.sched.Snapshot().Enabled {
		t.Fatal("Snapshot enabled, want off")
	}
	if len(env.api.userTags) == 0 && len(env.api.tagPatches) == 0 {
		t.Fatal("clears did not run")
	}
}

func TestReconcileOnPublishesAndRunsOnlyAfterMatch(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	var duringRows int
	env.api.duringTag = func() {
		env.api.mu.Lock()
		runs := env.api.runCalls
		env.api.mu.Unlock()
		if runs != 0 {
			t.Errorf("RunQueue calls during tag write = %d, want 0", runs)
		}
		if snap := env.sched.Snapshot(); snap != nil {
			duringRows = len(snap.Rows)
		}
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if duringRows != 0 {
		t.Fatalf("rows during tag write = %d, want the new plan held back", duringRows)
	}
	snap := env.sched.Snapshot()
	assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1 after the tags match", env.api.runCalls)
	}
}

func TestReconcileOnPauseFailureSkipsTags(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	env.api.updateErr = errors.New("pause")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.updateErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.updateErr)
	}
	assertNoTagOrQueue(t, env.api.calls)
	assertState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	if snap := env.sched.Snapshot(); snap == nil || !snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want the saved on switch", snap)
	}

	env.api.resetCalls()
	err = env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.updateErr) {
		t.Fatalf("retry Poll() error = %v, want %v", err, env.api.updateErr)
	}
	assertNoTagOrQueue(t, env.api.calls)
	assertState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
}

func TestStartupGroupMatchingFailureAttemptsSettingsBeforeTags(t *testing.T) {
	jobs := func() []printago.PrintJob {
		return []printago.PrintJob{
			taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p-old", "user.tags": "&=buddy-hold"}),
			taggedJob("parked", map[string]string{"filament.type": "PLA", "user.tags": "&=buddy-hold"}),
		}
	}

	t.Run("on", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		env.api.jobs = jobs()
		env.api.groupErr = errors.New("matching")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.groupErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.groupErr)
		}
		assertSettingsBeforeTags(t, env.api.calls)
		if !slices.Contains(env.api.calls, "group-matching") {
			t.Fatalf("calls = %v, want group matching to fail after the settings call is attempted", env.api.calls)
		}
		assertMatchingPaused(t, env.api.updates[0])
		assertNoTagOrQueue(t, env.api.calls)
		assertSwitch(t, env.path, true)
		if snap := env.sched.Snapshot(); snap == nil || !snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want the saved on switch", snap)
		}
	})

	t.Run("off", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		env.api.jobs = jobs()
		env.api.groupErr = errors.New("matching")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.groupErr) {
			t.Fatalf("Poll() error = %v, want %v", err, env.api.groupErr)
		}
		assertSettingsBeforeTags(t, env.api.calls)
		assertMatchingRestored(t, env.api.updates[0], true)
		assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"parked"}, remove: []string{"buddy-hold"}})
		assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
			"pinned": {"filament.type": "PLA"},
		})
		assertSwitch(t, env.path, false)
		if snap := env.sched.Snapshot(); snap == nil || snap.Enabled || snap.Err != err.Error() {
			t.Fatalf("Snapshot() = %+v, want off with the matching error", snap)
		}
	})

	t.Run("off restore fails", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		env.api.jobs = jobs()
		env.api.groupErr = errors.New("matching")
		env.api.updateErr = errors.New("restore")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.groupErr) {
			t.Fatalf("Poll() error = %v, want the matching error after the restore attempt", err)
		}
		assertSettingsBeforeTags(t, env.api.calls)
		assertMatchingRestored(t, env.api.updates[0], true)
		assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"parked"}, remove: []string{"buddy-hold"}})
		assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
			"pinned": {"filament.type": "PLA"},
		})
		assertState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})

		env.api.resetCalls()
		err = env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.groupErr) {
			t.Fatalf("retry Poll() error = %v, want the matching error", err)
		}
		if len(env.api.updates) != 1 {
			t.Fatalf("settings patches = %d, want the restore retried", len(env.api.updates))
		}
		assertMatchingRestored(t, env.api.updates[0], true)
		assertSwitch(t, env.path, false)
	})
}

func assertSettingsBeforeTags(t *testing.T, calls []string) {
	t.Helper()
	settings := slices.Index(calls, "patch-settings")
	if settings < 0 {
		t.Fatalf("calls = %v, want a settings call before tag writes", calls)
	}
	for _, call := range []string{"set-user-tags", "update-tags"} {
		if index := slices.Index(calls, call); index >= 0 && index < settings {
			t.Fatalf("calls = %v, want settings before %s", calls, call)
		}
	}
}

func TestReconcileOffClearsWhenMatchingFails(t *testing.T) {
	env := newEnableEnv(t)
	env.api.jobs = []printago.PrintJob{
		taggedJob("pinned", map[string]string{"filament.type": "PLA", "printer.id": "p-old", "user.tags": "&=buddy-hold"}),
		taggedJob("parked", map[string]string{"filament.type": "PLA", "user.tags": "&=buddy-hold"}),
	}
	env.api.groupErr = errors.New("matching")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, env.api.groupErr) {
		t.Fatalf("Poll() error = %v, want %v", err, env.api.groupErr)
	}
	assertUserTags(t, env.api.userTags, userTagCall{ids: []string{"parked"}, remove: []string{"buddy-hold"}})
	assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{
		"pinned": {"filament.type": "PLA"},
	})
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled || snap.Err != err.Error() {
		t.Fatalf("Snapshot() = %+v, want off with the matching error", snap)
	}
}

func TestReconcileSwitchDuringTagEndsPass(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	var once sync.Once
	env.api.duringTag = func() {
		once.Do(func() {
			if err := env.sched.Disable(context.Background()); err != nil {
				t.Errorf("Disable() during tag write error = %v", err)
			}
		})
	}

	done := make(chan error, 1)
	go func() {
		done <- env.sched.Poll(context.Background())
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Poll() error = %v, want the pass to stop after the saved switch", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Poll deadlocked while Disable ran during a tag call")
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
		PrioritizedJobIDs:  nil,
	})
	if env.api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0 after the switch turned off", env.api.runCalls)
	}

	env.api.duringTag = nil
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("next Poll() error = %v", err)
	}
	if env.sched.Snapshot().Enabled {
		t.Fatal("next plan enabled, want the saved off switch")
	}
	for _, patch := range env.api.tagPatches {
		if patch.tags["printer.id"] != "" {
			t.Fatalf("patch %s = %#v, want the off pass to clear printer.id", patch.id, patch.tags)
		}
	}
	if len(env.api.userTags) == 0 && len(env.api.tagPatches) == 0 {
		t.Fatal("next pass did not reconcile the off switch")
	}
}

func TestPollYieldsTagPassToLaterSave(t *testing.T) {
	t.Run("prioritize", func(t *testing.T) {
		env, release, pollDone := startPollBlockedInTag(t)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- env.sched.Prioritize(context.Background(), "young")
		}()
		waitForState(t, env.path, func(state smartqueue.State) bool {
			return slices.Contains(state.PrioritizedJobIDs, "young")
		})
		assertTagPassStillBlocked(t, env, done)
		release()

		if err := waitCall(t, pollDone, "Poll"); err != nil {
			t.Fatal(err)
		}
		if err := waitCall(t, done, "Prioritize"); err != nil {
			t.Fatal(err)
		}
		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "young", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		assertRow(t, snap, "old", smartqueue.Row{Status: smartqueue.StatusWaiting})
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1 from the later pass", env.api.runCalls)
		}
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "young" || env.api.tagPatches[0].tags["printer.id"] != "p1" {
			t.Fatalf("patches = %#v, want only the later pass to pin young", env.api.tagPatches)
		}
		if len(env.api.userTags) != 2 || !slices.Equal(env.api.userTags[1].ids, []string{"old"}) {
			t.Fatalf("user tags = %+v, want the in-flight hold on young and the later hold on old", env.api.userTags)
		}
		assertState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			PrioritizedJobIDs:  []string{"young"},
		})
	})

	t.Run("half-life", func(t *testing.T) {
		env, release, pollDone := startPollBlockedInTag(t)
		defer release()
		done := make(chan error, 1)
		go func() {
			done <- env.sched.SetHalfLife(context.Background(), "2h")
		}()
		waitForState(t, env.path, func(state smartqueue.State) bool {
			return state.HalfLife == "2h"
		})
		assertTagPassStillBlocked(t, env, done)
		release()

		if err := waitCall(t, pollDone, "Poll"); err != nil {
			t.Fatal(err)
		}
		if err := waitCall(t, done, "SetHalfLife"); err != nil {
			t.Fatal(err)
		}
		snap := env.sched.Snapshot()
		assertEnabled(t, snap)
		assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
		assertRow(t, snap, "young", smartqueue.Row{Status: smartqueue.StatusWaiting})
		if env.api.runCalls != 1 {
			t.Fatalf("RunQueue calls = %d, want 1 from the later pass", env.api.runCalls)
		}
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "old" {
			t.Fatalf("patches = %#v, want only the later pass to pin old", env.api.tagPatches)
		}
		state, err := smartqueue.LoadState(env.path)
		if err != nil {
			t.Fatal(err)
		}
		if state.HalfLife != "2h" || !state.Enabled || !state.HasMergingSnapshot || len(state.PrioritizedJobIDs) != 0 {
			t.Fatalf("state = %+v, want enabled, half-life 2h, and no prioritize mark", state)
		}
	})
}

func TestPrioritizeCanceledWhileTagPassBlockedReturnsContext(t *testing.T) {
	env, release, pollDone := startPollBlockedInTag(t)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- env.sched.Prioritize(ctx, "young")
	}()
	waitForState(t, env.path, func(state smartqueue.State) bool {
		return slices.Contains(state.PrioritizedJobIDs, "young")
	})
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Prioritize() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Prioritize did not return after cancel")
	}
	release()
	if err := waitCall(t, pollDone, "Poll"); err != nil {
		t.Fatal(err)
	}
	env.api.mu.Lock()
	defer env.api.mu.Unlock()
	if env.api.runCalls != 0 || len(env.api.tagPatches) != 0 {
		t.Fatalf("calls = %v, patches %#v, want the canceled pass to leave the blocked poll unpublished", env.api.calls, env.api.tagPatches)
	}
}

func startPollBlockedInTag(t *testing.T) (*enableEnv, func(), <-chan error) {
	t.Helper()
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var gate sync.Mutex
	first := true
	env.api.duringTag = func() {
		gate.Lock()
		block := first
		first = false
		gate.Unlock()
		if block {
			close(entered)
			<-releaseCh
		}
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	pollDone := make(chan error, 1)
	go func() {
		pollDone <- env.sched.Poll(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("Poll did not enter a tag write")
	}
	return env, release, pollDone
}

func assertTagPassStillBlocked(t *testing.T, env *enableEnv, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("later pass returned while Poll was blocked in a tag write: %v", err)
	default:
	}
	env.api.mu.Lock()
	defer env.api.mu.Unlock()
	if env.api.runCalls != 0 || len(env.api.tagPatches) != 0 {
		t.Fatalf("calls = %v, patches %#v, want no further tag write or queue run while the tag write is blocked", env.api.calls, env.api.tagPatches)
	}
}

func waitForState(t *testing.T, path string, ready func(smartqueue.State) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state, err := smartqueue.LoadState(path)
		if err == nil && ready(state) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("state did not become ready")
}

func TestReconcileCallUsesCallerDeadline(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	assertAboutTenSeconds(t, env.api.deadlines, "patch-settings")
	assertAboutTenSeconds(t, env.api.deadlines, "set-user-tags")
	assertAboutTenSeconds(t, env.api.deadlines, "update-tags")
	assertAboutTenSeconds(t, env.api.deadlines, "run-queue")

	env.api.resetCalls()
	parent, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	env.api.jobs = []printago.PrintJob{pendingJob("again", time.Hour)}
	env.api.groups = oneGroup("again", []string{"again"}, "p1", true, "")
	if err := env.sched.Poll(parent); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	for _, item := range env.api.deadlines {
		budget := item.deadline.Sub(item.at)
		if budget > time.Second {
			t.Fatalf("%s deadline budget = %s, want the caller deadline of 1s", item.call, budget)
		}
	}
}

func TestReconcileCancelAfterMatchPublishesPlan(t *testing.T) {
	t.Run("set half-life", func(t *testing.T) {
		env := freshEnabledQueue(t)
		ctx, cancel := context.WithCancel(context.Background())
		env.api.duringRun = func() { cancel() }

		err := env.sched.SetHalfLife(ctx, "2h")
		assertCanceledPlanPublished(t, env, err)
	})

	t.Run("prioritize", func(t *testing.T) {
		env := freshEnabledQueue(t)
		ctx, cancel := context.WithCancel(context.Background())
		env.api.duringRun = func() { cancel() }

		err := env.sched.Prioritize(ctx, "rush")
		assertCanceledPlanPublished(t, env, err)
	})
}

func TestReconcileCancelAfterTagWritesPublishesPlan(t *testing.T) {
	t.Run("set half-life", func(t *testing.T) {
		env := freshEnabledQueue(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.api.duringTag = func() { cancel() }

		err := env.sched.SetHalfLife(ctx, "2h")
		assertCanceledPlanVisible(t, env, err)
	})

	t.Run("prioritize", func(t *testing.T) {
		env := freshEnabledQueue(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.api.duringTag = func() { cancel() }

		err := env.sched.Prioritize(ctx, "rush")
		assertCanceledPlanVisible(t, env, err)
	})
}

func TestReconcileCancelBeforeTagWritesFinishDoesNotPublish(t *testing.T) {
	env := newEnableEnv(t)
	env.api.setSingleJob("baseline", true, "")
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	env.api.jobs = []printago.PrintJob{pendingJob("young", time.Hour), pendingJob("old", 2*time.Hour)}
	env.api.groups = oneGroup("young", []string{"young", "old"}, "p1", true, "")
	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	env.api.duringTag = func() {
		once.Do(func() { cancel() })
	}

	err := env.sched.SetHalfLife(ctx, "2h")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SetHalfLife() error = %v, want context.Canceled", err)
	}
	snap := env.sched.Snapshot()
	if _, ok := snap.Rows["young"]; ok {
		t.Fatalf("rows = %#v, want the new plan unpublished", snap.Rows)
	}
	if _, ok := snap.Rows["old"]; ok {
		t.Fatalf("rows = %#v, want the new plan unpublished", snap.Rows)
	}
	assertRow(t, snap, "baseline", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	env.api.mu.Lock()
	defer env.api.mu.Unlock()
	if len(env.api.userTags) == 0 || len(env.api.tagPatches) != 0 {
		t.Fatalf("user tags = %+v, patches = %#v, want the cancel before the remaining pin write", env.api.userTags, env.api.tagPatches)
	}
}

func TestReconcileGenerationChangeAfterTagWritesSkipsPlan(t *testing.T) {
	t.Run("disable", func(t *testing.T) {
		env := freshEnabledQueue(t)
		env.api.duringTag = func() {
			if err := env.sched.Disable(context.Background()); err != nil {
				t.Errorf("Disable() during tag write error = %v", err)
			}
		}

		if err := env.sched.SetHalfLife(context.Background(), "2h"); err != nil {
			t.Fatalf("SetHalfLife() error = %v, want the ended pass ignored", err)
		}
		assertStaleOnPlanUnpublished(t, env)
	})

	t.Run("disable and cancel", func(t *testing.T) {
		env := freshEnabledQueue(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.api.duringTag = func() {
			cancel()
			if err := env.sched.Disable(context.Background()); err != nil {
				t.Errorf("Disable() during tag write error = %v", err)
			}
		}

		err := env.sched.SetHalfLife(ctx, "2h")
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("SetHalfLife() error = %v, want nil or context.Canceled", err)
		}
		assertStaleOnPlanUnpublished(t, env)
	})
}

func assertCanceledPlanVisible(t *testing.T, env *enableEnv, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	snap := env.sched.Snapshot()
	assertRow(t, snap, "fresh", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	if _, ok := snap.Rows["old"]; ok {
		t.Fatalf("rows = %#v, want the new plan without the previous rows", snap.Rows)
	}
}

func assertStaleOnPlanUnpublished(t *testing.T, env *enableEnv) {
	t.Helper()
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want the saved off switch", snap)
	}
	if _, ok := snap.Rows["fresh"]; ok {
		t.Fatalf("rows = %#v, want the on-plan from the ended pass left unpublished", snap.Rows)
	}
	assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
}

func TestReconcileGenerationChangeDuringRunSkipsStalePlan(t *testing.T) {
	env := freshEnabledQueue(t)
	env.api.duringRun = func() {
		if err := env.sched.Disable(context.Background()); err != nil {
			t.Errorf("Disable() during queue run error = %v", err)
		}
	}

	if err := env.sched.SetHalfLife(context.Background(), "2h"); err != nil {
		t.Fatalf("SetHalfLife() error = %v, want the ended pass ignored", err)
	}
	snap := env.sched.Snapshot()
	if snap == nil || snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want the saved off switch", snap)
	}
	if _, ok := snap.Rows["fresh"]; ok {
		t.Fatalf("rows = %#v, want the on-plan from the ended pass left unpublished", snap.Rows)
	}
	assertRow(t, snap, "old", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
}

func freshEnabledQueue(t *testing.T) *enableEnv {
	t.Helper()
	env := newEnableEnv(t)
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	env.api.jobs = []printago.PrintJob{pendingJob("fresh", time.Hour)}
	env.api.groups = oneGroup("fresh", []string{"fresh"}, "p1", true, "")
	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	env.api.resetCalls()
	return env
}

func assertCanceledPlanPublished(t *testing.T, env *enableEnv, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	snap := env.sched.Snapshot()
	assertRow(t, snap, "fresh", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
	if _, ok := snap.Rows["old"]; ok {
		t.Fatalf("rows = %#v, want the new plan without the previous rows", snap.Rows)
	}
	if env.api.runCalls != 1 {
		t.Fatalf("RunQueue calls = %d, want 1", env.api.runCalls)
	}

	env.api.duringRun = nil
	env.api.runErr = nil
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("follow-up Poll() error = %v", err)
	}
	if env.api.runCalls != 2 {
		t.Fatalf("RunQueue calls = %d, want the queue run retried", env.api.runCalls)
	}
	assertRow(t, env.sched.Snapshot(), "fresh", smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1})
}

func TestReconcileCancelDoesNotTurnSwitchOff(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_ = env.sched.Poll(ctx)
	assertState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
	if snap := env.sched.Snapshot(); snap != nil && !snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want the saved on switch", snap)
	}
}

func TestReconcileSnapshotIsNotRebuiltMidPass(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	env.api.duringTag = func() {
		env.api.mu.Lock()
		env.api.jobs = append(env.api.jobs, pendingJob("late", 4*time.Hour))
		env.api.groups = oneGroup("late", []string{"young", "old", "late"}, "p1", true, "")
		env.api.mu.Unlock()
	}

	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	for _, call := range env.api.userTags {
		if slices.Contains(call.ids, "late") {
			t.Fatalf("user tags = %+v, want late left for the next pass", env.api.userTags)
		}
	}
	for _, patch := range env.api.tagPatches {
		if patch.id == "late" {
			t.Fatalf("tag patches = %#v, want late left for the next pass", env.api.tagPatches)
		}
	}

	env.api.duringTag = nil
	env.api.resetCalls()
	if err := env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("next Poll() error = %v", err)
	}
	seen := false
	for _, call := range env.api.userTags {
		if slices.Contains(call.ids, "late") {
			seen = true
		}
	}
	for _, patch := range env.api.tagPatches {
		if patch.id == "late" {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("next pass user %#v patches %#v, want late reconciled from the new snapshot", env.api.userTags, env.api.tagPatches)
	}
}

func TestReconcileKickAppliesTags(t *testing.T) {
	env := newEnableEnv(t)
	jobsSeen := make(chan struct{})
	env.api.jobsSeen = jobsSeen
	env.api.userTagSeen = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- env.sched.Run(ctx)
	}()
	select {
	case <-jobsSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("poll did not start")
	}
	waitForPlan(t, env.sched)

	env.api.mu.Lock()
	env.api.jobs = []printago.PrintJob{pendingJob("fresh", time.Hour)}
	env.api.groups = oneGroup("fresh", []string{"fresh"}, "p1", false, "material-match")
	env.api.mu.Unlock()
	if err := env.sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}

	select {
	case <-env.api.userTagSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("kicked pass did not apply buddy-hold")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            true,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
}

func waitForPlan(t *testing.T, sched *smartqueue.Scheduler) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sched.Snapshot() != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("plan was not published")
}

func assertPollReads(t *testing.T, api *enableAPI) {
	t.Helper()
	for _, call := range []string{"get-jobs", "get-printers", "get-slots", "group-matching"} {
		if !slices.Contains(api.calls, call) {
			t.Fatalf("calls = %v, want %s", api.calls, call)
		}
	}
}

func assertNoPrintagoWrites(t *testing.T, api *enableAPI) {
	t.Helper()
	for _, call := range api.calls {
		switch call {
		case "patch-settings", "update-tags", "set-user-tags", "run-queue":
			t.Fatalf("calls = %v, want no settings patch, job patch, or queue run", api.calls)
		}
	}
}

func assertNoJobOrSettingsPatches(t *testing.T, api *enableAPI) {
	t.Helper()
	for _, call := range api.calls {
		switch call {
		case "patch-settings", "update-tags", "set-user-tags":
			t.Fatalf("calls = %v, want no settings or job patch", api.calls)
		}
	}
}

func newClockEnv(t *testing.T, now func() time.Time) *enableEnv {
	t.Helper()
	api := &enableAPI{}
	api.setOlderWins()
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := smartqueue.SaveState(path, smartqueue.State{}); err != nil {
		t.Fatal(err)
	}
	api.statePath = path
	sched := smartqueue.NewScheduler(api, smartqueue.Config{
		HalfLife:     30 * time.Minute,
		PollInterval: time.Hour,
		StateFile:    path,
		Now:          now,
	})
	return &enableEnv{api: api, sched: sched, path: path}
}

func holdJob(id string, age time.Duration) printago.PrintJob {
	job := pendingJob(id, age)
	job.RequiredPrinterTags = map[string]string{
		"filament.type": "PLA",
		"user.tags":     "&=buddy-hold",
	}
	return job
}

func pinnedHoldJob(id string, age time.Duration, printerID string) printago.PrintJob {
	job := pendingJob(id, age)
	job.RequiredPrinterTags = map[string]string{
		"filament.type": "PLA",
		"printer.id":    printerID,
		"user.tags":     "&=buddy-hold",
	}
	return job
}

func apiStatus(status int) error {
	return &printago.APIError{Status: status}
}

func assertTagUpdateFailed(t *testing.T, snap *smartqueue.Plan, cause error) {
	t.Helper()
	if snap == nil {
		t.Fatal("Snapshot() = nil")
	}
	want := "Smart queue update failed: " + cause.Error()
	if snap.Err != want {
		t.Fatalf("Err = %q, want %q", snap.Err, want)
	}
}

func assertSwitch(t *testing.T, path string, enabled bool) {
	t.Helper()
	state, err := smartqueue.LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Enabled != enabled {
		t.Fatalf("enabled = %v, want %v", state.Enabled, enabled)
	}
}

func TestReconcileBackoff(t *testing.T) {
	t.Run("rate limit", func(t *testing.T) {
		at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		env := newClockEnv(t, func() time.Time { return at })
		env.api.jobs = []printago.PrintJob{
			holdJob("a", 2*time.Hour),
			pinnedHoldJob("c", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("a", []string{"a", "c"}, "p1", true, "")
		cause := apiStatus(429)
		env.api.userTagErrFn = func([]string) error { return cause }

		delays := []time.Duration{
			time.Second,
			2 * time.Second,
			4 * time.Second,
			8 * time.Second,
			16 * time.Second,
			60 * time.Second,
			60 * time.Second,
		}
		for i, delay := range delays {
			beforeTags := len(env.api.userTags)
			beforePins := len(env.api.tagPatches)
			err := env.sched.Poll(context.Background())
			if err == nil || !strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("attempt %d error = %v, want the 429 cause", i, err)
			}
			if len(env.api.userTags) != beforeTags+1 {
				t.Fatalf("attempt %d user tag calls = %d, want one more", i, len(env.api.userTags))
			}
			if len(env.api.tagPatches) != beforePins {
				t.Fatalf("attempt %d pins = %#v, want the pass to stop before the pin", i, env.api.tagPatches)
			}
			assertTagUpdateFailed(t, env.sched.Snapshot(), cause)
			assertSwitch(t, env.path, false)
			if env.sched.Snapshot().Enabled {
				t.Fatal("published switch flipped on")
			}

			heldTags := len(env.api.userTags)
			if err = env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("attempt %d poll during backoff error = %v", i, err)
			}
			if len(env.api.userTags) != heldTags || len(env.api.tagPatches) != beforePins {
				t.Fatalf("attempt %d wrote tags during backoff", i)
			}
			assertTagUpdateFailed(t, env.sched.Snapshot(), cause)

			at = at.Add(delay - time.Nanosecond)
			if err = env.sched.Poll(context.Background()); err != nil {
				t.Fatalf("attempt %d early poll error = %v", i, err)
			}
			if len(env.api.userTags) != heldTags || len(env.api.tagPatches) != beforePins {
				t.Fatalf("attempt %d wrote tags %s early", i, time.Nanosecond)
			}
			at = at.Add(time.Nanosecond)
		}

		env.api.userTagErrFn = nil
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() after backoff error = %v", err)
		}
		if env.sched.Snapshot().Err != "" {
			t.Fatalf("Err = %q, want empty after the tag write succeeds", env.sched.Snapshot().Err)
		}
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "c" {
			t.Fatalf("pins = %#v, want the held pin on the successful pass", env.api.tagPatches)
		}

		env.api.jobs = []printago.PrintJob{holdJob("again", time.Hour)}
		env.api.groups = oneGroup("again", []string{"again"}, "p1", true, "")
		env.api.userTagErrFn = func([]string) error { return cause }
		if err := env.sched.Poll(context.Background()); err == nil {
			t.Fatal("Poll() error = nil, want a 429 after the successful write")
		}
		at = at.Add(time.Second - time.Nanosecond)
		held := len(env.api.userTags)
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("poll before the reset delay error = %v", err)
		}
		if len(env.api.userTags) != held {
			t.Fatal("success did not reset the next wait to 1s")
		}
		at = at.Add(time.Nanosecond)
		env.api.userTagErrFn = nil
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() at 1s error = %v", err)
		}
		if len(env.api.userTags) != held+1 {
			t.Fatalf("user tag calls = %d, want the write 1s after the later 429", len(env.api.userTags))
		}
	})

	t.Run("continues from current tags", func(t *testing.T) {
		at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		env := newClockEnv(t, func() time.Time { return at })
		env.api.jobs = []printago.PrintJob{
			holdJob("a", 3*time.Hour),
			holdJob("b", 2*time.Hour),
			pinnedHoldJob("c", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("a", []string{"a", "b", "c"}, "p1", true, "")
		env.api.userTagErrFn = func([]string) error { return apiStatus(429) }

		if err := env.sched.Poll(context.Background()); err == nil {
			t.Fatal("Poll() error = nil, want a 429")
		}
		if len(env.api.userTags) != 1 || !slices.Equal(env.api.userTags[0].ids, []string{"a", "b"}) {
			t.Fatalf("user tags = %+v, want one batch of a and b", env.api.userTags)
		}
		if len(env.api.tagPatches) != 0 {
			t.Fatalf("pins = %#v, want none after the 429", env.api.tagPatches)
		}

		for i := range env.api.jobs {
			if env.api.jobs[i].ID == "a" {
				env.api.jobs[i].RequiredPrinterTags = map[string]string{"filament.type": "PLA"}
			}
		}
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("poll during backoff error = %v", err)
		}
		if len(env.api.userTags) != 1 || len(env.api.tagPatches) != 0 {
			t.Fatal("backoff poll wrote tags")
		}

		at = at.Add(time.Second)
		env.api.userTagErrFn = nil
		if err := env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		if len(env.api.userTags) != 2 || !slices.Equal(env.api.userTags[1].ids, []string{"b"}) {
			t.Fatalf("next user tags = %+v, want only b from the tags Printago has now", env.api.userTags)
		}
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "c" {
			t.Fatalf("pins = %#v, want c", env.api.tagPatches)
		}
	})

	t.Run("on keeps switch", func(t *testing.T) {
		at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		env := newClockEnv(t, func() time.Time { return at })
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true})
		env.api.jobs = []printago.PrintJob{pendingJob("park", time.Hour)}
		env.api.groups = oneGroup("park", []string{"park"}, "p1", false, "material-match")
		cause := apiStatus(429)
		env.api.userTagErrFn = func([]string) error { return cause }

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), cause.Error()) {
			t.Fatalf("Poll() error = %v, want the 429 cause", err)
		}
		assertTagUpdateFailed(t, env.sched.Snapshot(), cause)
		assertSwitch(t, env.path, true)
		if !env.sched.Snapshot().Enabled {
			t.Fatal("published switch flipped off")
		}
		if env.api.runCalls != 0 || len(env.api.tagPatches) != 0 {
			t.Fatalf("runs = %d pins = %#v, want the pass to stop", env.api.runCalls, env.api.tagPatches)
		}
	})
}

func TestReconcileConflict(t *testing.T) {
	t.Run("splits then names a one id conflict", func(t *testing.T) {
		env := newClockEnv(t, time.Now)
		env.api.jobs = []printago.PrintJob{
			holdJob("a", 5*time.Hour),
			holdJob("b", 4*time.Hour),
			holdJob("c", 3*time.Hour),
			holdJob("d", 2*time.Hour),
			pinnedHoldJob("e", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("a", []string{"a", "b", "c", "d", "e"}, "p1", true, "")
		cause := apiStatus(409)
		env.api.userTagErrFn = func(ids []string) error {
			if slices.Contains(ids, "a") {
				return cause
			}
			return nil
		}

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "a") {
			t.Fatalf("Poll() error = %v, want the 409 cause and job a", err)
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{
			{"a", "b", "c", "d"},
			{"a", "b"},
			{"a"},
			{"b"},
			{"c", "d"},
		})
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "e" {
			t.Fatalf("pins = %#v, want e in the same pass", env.api.tagPatches)
		}
		if tags := jobTag(t, env.api, "a"); tags["user.tags"] != "&=buddy-hold" {
			t.Fatalf("a tags = %#v, want the 409 requests to leave a unchanged", tags)
		}
		for _, id := range []string{"b", "c", "d"} {
			if tags := jobTag(t, env.api, id); tags["user.tags"] != "" {
				t.Fatalf("%s tags = %#v, want buddy-hold removed", id, tags)
			}
		}
		snap := env.sched.Snapshot()
		if snap == nil || !strings.HasPrefix(snap.Err, "Smart queue update failed: ") || !strings.Contains(snap.Err, cause.Error()) || !strings.Contains(snap.Err, "a") {
			t.Fatalf("Err = %q, want the 409 cause and job a", snapErr(snap))
		}
		assertSwitch(t, env.path, false)

		before := len(env.api.userTags)
		err = env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "a") {
			t.Fatalf("retry Poll() error = %v, want the 409 cause to remain", err)
		}
		if len(env.api.userTags) != before+1 || !slices.Equal(env.api.userTags[before].ids, []string{"a"}) {
			t.Fatalf("retry user tags = %+v, want only a", env.api.userTags[before:])
		}
		if env.sched.Snapshot().Err == "" || !strings.Contains(env.sched.Snapshot().Err, cause.Error()) {
			t.Fatalf("Err = %q, want the 409 cause until a clean pass", env.sched.Snapshot().Err)
		}

		env.api.userTagErrFn = nil
		if err = env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("clean Poll() error = %v", err)
		}
		if env.sched.Snapshot().Err != "" {
			t.Fatalf("Err = %q, want empty after a pass with no tag error", env.sched.Snapshot().Err)
		}
	})

	t.Run("odd list uses integer half", func(t *testing.T) {
		env := newClockEnv(t, time.Now)
		env.api.jobs = []printago.PrintJob{
			holdJob("a", 3*time.Hour),
			holdJob("b", 2*time.Hour),
			holdJob("c", time.Hour),
		}
		env.api.groups = oneGroup("a", []string{"a", "b", "c"}, "p1", true, "")
		env.api.userTagErrFn = func(ids []string) error {
			if len(ids) != 2 {
				return apiStatus(409)
			}
			return nil
		}

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), "a") {
			t.Fatalf("Poll() error = %v, want job a named", err)
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{
			{"a", "b", "c"},
			{"a"},
			{"b", "c"},
		})
	})
}

func TestReconcileBadRequest(t *testing.T) {
	t.Run("batch", func(t *testing.T) {
		env := newClockEnv(t, time.Now)
		env.api.jobs = []printago.PrintJob{
			holdJob("a", 3*time.Hour),
			holdJob("b", 2*time.Hour),
			pinnedHoldJob("c", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("a", []string{"a", "b", "c"}, "p1", true, "")
		cause := apiStatus(400)
		env.api.userTagErrFn = func([]string) error { return cause }

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), cause.Error()) {
			t.Fatalf("Poll() error = %v, want the 400 cause", err)
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{{"a", "b"}})
		if len(env.api.tagPatches) != 0 {
			t.Fatalf("pins = %#v, want the pass to stop", env.api.tagPatches)
		}
		if tags := jobTag(t, env.api, "a"); tags["user.tags"] != "&=buddy-hold" {
			t.Fatalf("a tags = %#v, want the failed call to change nothing", tags)
		}
		assertTagUpdateFailed(t, env.sched.Snapshot(), cause)
		assertSwitch(t, env.path, false)

		err = env.sched.Poll(context.Background())
		if err == nil {
			t.Fatal("immediate retry Poll() error = nil, want the 400 again")
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{{"a", "b"}, {"a", "b"}})
		if len(env.api.tagPatches) != 0 {
			t.Fatal("retry wrote a pin")
		}

		env.api.userTagErrFn = nil
		if err = env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("next Poll() error = %v", err)
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{{"a", "b"}, {"a", "b"}, {"a", "b"}})
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "c" {
			t.Fatalf("pins = %#v, want the next pass to retry the pin", env.api.tagPatches)
		}
		if env.sched.Snapshot().Err != "" {
			t.Fatalf("Err = %q, want empty", env.sched.Snapshot().Err)
		}
	})

	t.Run("pin", func(t *testing.T) {
		env := newClockEnv(t, time.Now)
		env.api.jobs = []printago.PrintJob{
			holdJob("z", 3*time.Hour),
			pinnedHoldJob("a", 2*time.Hour, "p-old"),
			pinnedHoldJob("b", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("z", []string{"z", "a", "b"}, "p1", true, "")
		cause := apiStatus(400)
		env.api.pinErrFn = func(id string) error {
			if id == "a" {
				return cause
			}
			return nil
		}

		err := env.sched.Poll(context.Background())
		if err == nil || !strings.Contains(err.Error(), cause.Error()) {
			t.Fatalf("Poll() error = %v, want the 400 cause", err)
		}
		assertUserTagIDs(t, env.api.userTags, [][]string{{"z"}})
		if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "a" {
			t.Fatalf("pins = %#v, want only a and a stop before b", env.api.tagPatches)
		}
		if tags := jobTag(t, env.api, "a"); tags["printer.id"] != "p-old" {
			t.Fatalf("a tags = %#v, want the failed pin to change nothing", tags)
		}
		assertTagUpdateFailed(t, env.sched.Snapshot(), cause)

		env.api.pinErrFn = nil
		if err = env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("next Poll() error = %v", err)
		}
		if len(env.api.tagPatches) != 3 || env.api.tagPatches[1].id != "a" || env.api.tagPatches[2].id != "b" {
			t.Fatalf("pins = %#v, want the next pass to retry a and then b", env.api.tagPatches)
		}
		if env.sched.Snapshot().Err != "" {
			t.Fatalf("Err = %q, want empty", env.sched.Snapshot().Err)
		}
	})
}

func TestReconcileUnparseable(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	good := pendingJob("good", 2*time.Hour)
	bad := pendingJob("bad", time.Hour)
	bad.RequiredPrinterTags = map[string]string{
		"filament.type": "PLA",
		"user.tags":     "not-a-list",
	}
	env.api.jobs = []printago.PrintJob{good, bad}
	env.api.groups = oneGroup("good", []string{"good", "bad"}, "p1", true, "")

	err := env.sched.Poll(context.Background())
	if !errors.Is(err, smartqueue.ErrUserTags) || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("Poll() error = %v, want ErrUserTags naming bad", err)
	}
	if len(env.api.tagPatches) != 1 || env.api.tagPatches[0].id != "good" {
		t.Fatalf("pins = %#v, want good written and bad skipped", env.api.tagPatches)
	}
	for _, call := range env.api.userTags {
		if slices.Contains(call.ids, "bad") {
			t.Fatalf("user tags = %+v, want bad skipped", env.api.userTags)
		}
	}
	snap := env.sched.Snapshot()
	if snap == nil || !snap.Enabled || !strings.Contains(snap.Err, "bad") {
		t.Fatalf("Snapshot() = %+v, want on and the bad job id", snap)
	}
	if _, published := snap.Rows["good"]; published || env.api.runCalls != 0 {
		t.Fatalf("rows = %#v runs = %d, want the new plan held and the queue idle", snap.Rows, env.api.runCalls)
	}

	env.api.resetCalls()
	err = env.sched.Poll(context.Background())
	if !errors.Is(err, smartqueue.ErrUserTags) || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("later Poll() error = %v, want the bad job to keep the pass from finishing clean", err)
	}
	snap = env.sched.Snapshot()
	if _, published := snap.Rows["good"]; published || env.api.runCalls != 0 || !strings.Contains(snap.Err, "bad") {
		t.Fatalf("later snapshot = %+v runs = %d, want the plan unpublished and the queue idle", snap, env.api.runCalls)
	}
}

func TestSettingsRetry(t *testing.T) {
	t.Run("on", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            true,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		env.api.updateErr = errors.New("pause")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("Poll() error = %v, want the pause error", err)
		}
		assertNoTagOrQueue(t, env.api.calls)
		assertSwitch(t, env.path, true)
		if snap := env.sched.Snapshot(); snap == nil || !snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want the saved on switch", snap)
		}

		env.api.resetCalls()
		err = env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("retry Poll() error = %v, want the pause retried", err)
		}
		if len(env.api.updates) != 1 {
			t.Fatalf("settings patches = %d, want the pause retried", len(env.api.updates))
		}
		assertMatchingPaused(t, env.api.updates[0])
		assertNoTagOrQueue(t, env.api.calls)
		assertSwitch(t, env.path, true)

		env.api.updateErr = nil
		env.api.resetCalls()
		if err = env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
		assertMatchingPaused(t, env.api.updates[0])
		assertSwitch(t, env.path, true)
	})

	t.Run("off", func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{
			Enabled:            false,
			HasMergingSnapshot: true,
			AutomaticMerging:   true,
		})
		env.api.jobs = []printago.PrintJob{
			holdJob("parked", 2*time.Hour),
			pinnedHoldJob("pinned", time.Hour, "p-old"),
		}
		env.api.groups = oneGroup("pinned", []string{"pinned", "parked"}, "p1", true, "")
		env.api.updateErr = errors.New("restore")

		err := env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("Poll() error = %v, want the restore error", err)
		}
		if len(env.api.updates) != 1 {
			t.Fatalf("settings patches = %#v, want one restore", env.api.updates)
		}
		assertMatchingRestored(t, env.api.updates[0], true)
		assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
		assertSwitch(t, env.path, false)
		if snap := env.sched.Snapshot(); snap == nil || snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want the saved off switch", snap)
		}

		env.api.resetCalls()
		err = env.sched.Poll(context.Background())
		if !errors.Is(err, env.api.updateErr) {
			t.Fatalf("retry Poll() error = %v, want the restore retried", err)
		}
		if len(env.api.updates) != 1 {
			t.Fatalf("settings patches = %d, want the restore retried", len(env.api.updates))
		}
		assertMatchingRestored(t, env.api.updates[0], true)
		assertSwitch(t, env.path, false)

		env.api.updateErr = nil
		env.api.jobs = []printago.PrintJob{holdJob("again", time.Hour)}
		env.api.groups = oneGroup("again", []string{"again"}, "p1", true, "")
		env.api.resetCalls()
		if err = env.sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		assertCallOrder(t, env.api.calls, "patch-settings", "set-user-tags")
		assertMatchingRestored(t, env.api.updates[0], true)
		assertSwitch(t, env.path, false)
	})
}

func assertUserTagIDs(t *testing.T, got []userTagCall, want [][]string) {
	t.Helper()
	gotIDs := make([][]string, len(got))
	for i, call := range got {
		gotIDs[i] = call.ids
	}
	if len(got) != len(want) {
		t.Fatalf("user tag ids = %#v, want %#v", gotIDs, want)
	}
	for i := range want {
		if !slices.Equal(got[i].ids, want[i]) {
			t.Fatalf("user tag ids = %#v, want %#v", gotIDs, want)
		}
	}
}

func TestDisableRetriesSnapshotClearWhenSaveFails(t *testing.T) {
	env := newEnableEnv(t)
	saveSchedulerState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})
	dir := filepath.Dir(env.path)
	env.api.duringSettings = func() {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Errorf("Chmod() error = %v", err)
		}
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o755)
	})

	err := env.sched.Disable(context.Background())
	if err == nil {
		t.Fatal("Disable() error = nil, want the snapshot clear to fail")
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: true,
		AutomaticMerging:   true,
	})

	if err = os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	env.api.duringSettings = nil
	env.api.resetCalls()
	if err = env.sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v, want the snapshot clear retried", err)
	}
	if len(env.api.updates) != 1 {
		t.Fatalf("settings patches = %d, want the restore retried", len(env.api.updates))
	}
	assertState(t, env.path, smartqueue.State{
		Enabled:            false,
		HasMergingSnapshot: false,
		AutomaticMerging:   true,
	})
}

func jobTag(t *testing.T, api *enableAPI, id string) map[string]string {
	t.Helper()
	for _, job := range api.jobs {
		if job.ID == id {
			return job.RequiredPrinterTags
		}
	}
	t.Fatalf("job %s not found", id)
	return nil
}

func snapErr(snap *smartqueue.Plan) string {
	if snap == nil {
		return ""
	}
	return snap.Err
}

func TestStoreFencesAutomation(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprintf("disconnect after write %d", count), func(t *testing.T) {
			env := newEnableEnv(t)
			ctx := t.Context()
			store := printago.NewStore(env.api)
			sched := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: env.path})
			if err := sched.Enable(ctx); err != nil {
				t.Fatal(err)
			}
			if len(env.api.updates) != 1 {
				t.Fatal("manual enable blocked")
			}
			store.Connected(ctx)
			store.ConnectionLost()
			if err := sched.Prioritize(ctx, "old"); err != nil {
				t.Fatal(err)
			}
			env.api.slotsErr = errors.New("unavailable")
			store.Connected(ctx)
			if err := sched.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			assertNoTagOrQueue(t, env.api.calls)
			env.api.slotsErr = nil
			store.Connected(ctx)
			writes := 0
			env.api.duringTag = func() {
				writes++
				if writes == count {
					store.ConnectionLost()
					store.Connected(ctx)
				}
			}
			if err := sched.Poll(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if writes != count || env.api.runCalls != 0 {
				t.Fatalf("writes = %d, dispatches = %d", writes, env.api.runCalls)
			}
			env.api.duringTag = nil
			if err := sched.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			if env.api.runCalls != 1 {
				t.Fatal("expected fresh dispatch on recovery", env.api.calls)
			}
		})
	}
}

type interruptedSettings struct {
	*enableAPI
	disconnect func()
}

func (a *interruptedSettings) UpdateStoreSettings(ctx context.Context, _ printago.StoreSettingsUpdate) error {
	a.disconnect()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return errors.New("settings call was not canceled")
	}
}

func TestStoreStopsAutomaticSettings(t *testing.T) {
	env := freshEnabledQueue(t)
	api := &interruptedSettings{enableAPI: env.api}
	store := printago.NewStore(api)
	sched := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: env.path})
	calls := 0
	api.disconnect = func() { calls++; store.ConnectionLost() }
	if err := sched.Poll(t.Context()); err != nil || calls != 0 {
		t.Fatalf("startup settings calls=%d err=%v", calls, err)
	}
	store.Connected(t.Context())
	if err := sched.Poll(t.Context()); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("settings calls=%d err=%v", calls, err)
	}
	if err := sched.Poll(t.Context()); err != nil || calls != 1 {
		t.Fatalf("paused settings calls=%d err=%v", calls, err)
	}
}

func TestLowPriorityUsesSharedSettings(t *testing.T) {
	env := newEnableEnv(t)
	low := pendingJob("low", time.Hour)
	low.Priority = smartqueue.LowPriority
	env.api.jobs = []printago.PrintJob{low}
	env.api.groups = oneGroup("low", []string{"low"}, "p1", true, "")
	env.api.settingsErr = errors.New("unavailable")
	store := printago.NewStore(env.api)
	ctx := t.Context()
	store.Connected(ctx)
	sched := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: env.path})
	check := func(known, enabled bool) {
		t.Helper()
		env.api.resetCalls()
		if err := sched.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		snap := store.Snapshot()
		assigned := sched.Snapshot().Rows["low"].Status == smartqueue.StatusAssigned
		if snap.LowKnown != known || snap.LowPriority != enabled || assigned != enabled || slices.Contains(env.api.calls, "get-settings") {
			t.Fatalf("known=%t enabled=%t assigned=%t calls=%v", snap.LowKnown, snap.LowPriority, assigned, env.api.calls)
		}
	}
	check(false, false)
	env.api.settingsErr = nil
	env.api.settings.ProcessLowPriorityJobs = true
	if _, err := store.GetStoreSettings(ctx); err != nil {
		t.Fatal(err)
	}
	check(true, true)
	env.api.settingsErr = errors.New("transient")
	if err := sched.Enable(ctx); err == nil {
		t.Fatal("enable used stale merging setting")
	}
	check(true, true)
	env.api.settingsErr = nil
	env.api.settings.ProcessLowPriorityJobs = false
	if _, err := store.GetStoreSettings(ctx); err != nil {
		t.Fatal(err)
	}
	check(true, false)
	env.api.settings.PlateMerging.AutomaticMerging = true
	if err := sched.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	if state, err := smartqueue.LoadState(env.path); err != nil || !state.AutomaticMerging {
		t.Fatalf("merging snapshot=%v err=%v", state, err)
	}
}

func TestUnknownMatchingPreventsWrites(t *testing.T) {
	for _, reason := range []string{"missing member", "incomplete retry", "missing representative", "duplicate membership", "missing printer", "missing check", "empty comparison", "no failed comparison"} {
		t.Run(reason, func(t *testing.T) {
			env := newEnableEnv(t)
			setTagsMatchReady(env.api, true)
			p := &env.api.trouble.Printers[0]
			switch reason {
			case "missing representative":
				env.api.groups.Groups[0].RepresentativePrintJobID = ""
			case "duplicate membership":
				env.api.groups.Groups = append(env.api.groups.Groups, env.api.groups.Groups[0])
			case "missing member":
				env.api.groups.Groups = nil
			case "incomplete retry":
				env.api.groupScript = []scriptedMatch{{result: printago.GroupMatchingResult{Truncated: true}}, {}}
			case "missing printer":
				p.PrinterID = "other"
			case "missing check":
				p.Checks = p.Checks[:1]
			case "empty comparison":
				p.Checks[1].Comparisons = nil
			case "no failed comparison":
				p.Checks[1].Comparisons = p.Checks[1].Comparisons[2:]
			}
			if err := env.sched.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := env.sched.Poll(t.Context()); err == nil {
				t.Error("expected incomplete matching error")
			}
			assertNoTagOrQueue(t, env.api.calls)
		})
	}
}

func TestPlateFailureRequiresEveryDirectTagComparison(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model []printago.TroubleshootComparison
	}{
		{"omitted model", nil},
		{"different model", []printago.TroubleshootComparison{{Key: "model", Requirement: "P2", Matched: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnableEnv(t)
			setTagsMatchReady(env.api, true)
			env.api.jobs[0].RequiredPrinterTags = map[string]string{
				"build_plate_smooth": "1", "model": "P1", "filament.type": "PLA", "user.tags": "&=nozzle_04|build_plate_smooth",
			}
			env.api.printers[0].Tags = []string{"nozzle_04"}
			env.api.trouble.Printers[0].Checks[1].Comparisons = append([]printago.TroubleshootComparison{
				{Key: "build_plate_smooth", Requirement: "1"},
				{Key: "filament.type", Requirement: "PLA", Matched: true},
			}, tc.model...)
			if err := env.sched.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := env.sched.Poll(t.Context()); err == nil {
				t.Error("expected incomplete matching error")
			}
			assertNoTagOrQueue(t, env.api.calls)
		})
	}
}

func TestCompoundReservationPreservesOperatorTags(t *testing.T) {
	env := newEnableEnv(t)
	setTagsMatchReady(env.api, true)
	const requirement = "&=build_plate_smooth|nozzle_04|buddy-hold"
	env.api.jobs[0].RequiredPrinterTags = map[string]string{"build_plate_smooth": "1", "user.tags": requirement, "model": "P1"}
	env.api.printers[0].Tags = []string{"nozzle_04"}
	env.api.trouble.Printers[0].Checks[1].Comparisons = []printago.TroubleshootComparison{{Key: "user.tags", Requirement: requirement}, {Key: "model", Requirement: "P1", Matched: true}, {Key: "build_plate_smooth", Requirement: "1"}}
	if err := env.sched.Enable(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := env.sched.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertTagPatches(t, env.api.tagPatches, map[string]map[string]string{"job-1": {"printer.id": "p1", "model": "P1", "build_plate_smooth": "1", "user.tags": "&=build_plate_smooth|nozzle_04"}})
}

func TestJobPlatePreferenceWithoutTroubleshooting(t *testing.T) {
	for key, value := range map[string]string{"build_plate_smooth": "1", "user.tags": "&=build_plate_smooth|nozzle_04"} {
		t.Run(key, func(t *testing.T) {
			env := newEnableEnv(t)
			env.api.setSingleJob("job-1", true, "")
			env.api.jobs[0].RequiredPrinterTags = map[string]string{key: value}
			env.api.printers[0].Tags = []string{"nozzle_04"}
			env.api.printers = append(env.api.printers, printago.Printer{ID: "p2", Tags: []string{"build_plate_smooth", "nozzle_04"}})
			g := &env.api.groups.Groups[0]
			g.Printers = append(g.Printers, printago.MatchPrinterVerdict{PrinterID: "p2", Matched: true})
			if err := env.sched.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := env.sched.Snapshot().Rows["job-1"].PrinterID; got != "p2" {
				t.Errorf("printer = %q, want p2", got)
			}
		})
	}
}

func TestPlateOnlyComparisonCannotHideMissingNozzle(t *testing.T) {
	env := newEnableEnv(t)
	setTagsMatchReady(env.api, true)
	env.api.jobs[0].RequiredPrinterTags = map[string]string{"user.tags": "&=build_plate_smooth|nozzle_04"}
	env.api.trouble.Printers[0].Checks[1].Comparisons = []printago.TroubleshootComparison{{Key: "build_plate_smooth", Requirement: "1"}}
	if err := env.sched.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := env.sched.Snapshot().Rows["job-1"]; got.Status == smartqueue.StatusAssigned {
		t.Errorf("assigned without nozzle: %+v", got)
	}
}
