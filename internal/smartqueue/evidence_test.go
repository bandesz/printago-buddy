package smartqueue_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type evidenceAPI struct {
	*enableAPI
	snap       printago.Snapshot
	afterMatch func()
}

func (a *evidenceAPI) Snapshot() printago.Snapshot { return a.snap }

func (a *evidenceAPI) GroupMatching(ctx context.Context, ids []string) (printago.GroupMatchingResult, error) {
	a.groups.Groups = nil
	for _, id := range ids {
		a.groups.Groups = append(a.groups.Groups, oneGroup(id, []string{id}, "p1", false, "tags-match").Groups...)
	}
	result, err := a.enableAPI.GroupMatching(ctx, ids)
	if a.afterMatch != nil {
		a.afterMatch()
	}
	return result, err
}

func evidenceQueue(t *testing.T) (*evidenceAPI, *smartqueue.Scheduler) {
	env := newEnableEnv(t)
	setTagsMatchReady(env.api, false)
	jobs := []printago.PrintJob{pendingJob("a", time.Hour), pendingJob("b", 2*time.Hour)}
	for i := range jobs {
		jobs[i].PartID = &jobs[i].ID
	}
	env.api.jobs = jobs
	api := &evidenceAPI{enableAPI: env.api, snap: printago.Snapshot{
		Ready: true, Pending: jobs, Printers: map[string]printago.Printer{"p1": env.api.printers[0]},
		Assignments: map[string]printago.PartMaterialAssignment{}, Materials: map[string]printago.Material{},
		Slots: map[string]printago.PrinterSlot{},
	}}
	return api, smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path})
}

func TestMatchingDependencies(t *testing.T) {
	a, s := evidenceQueue(t)
	jobs := a.snap.Pending
	poll := func(want ...string) {
		t.Helper()
		a.groupIDs = nil
		a.troubleIDs = nil
		a.snap.Revision++
		if err := s.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(want) == 0 && len(a.groupIDs) != 0 || len(want) != 0 && (len(a.groupIDs) != 1 || !slices.Equal(a.groupIDs[0], want)) || !slices.Equal(a.troubleIDs, want) {
			t.Fatalf("matching %v troubleshooting %v, want %v", a.groupIDs, a.troubleIDs, want)
		}
	}
	poll("a", "b")
	jobs[0].Priority++
	jobs[0].Label = "display"
	poll()
	if err := s.Prioritize(t.Context(), "a"); err != nil || len(a.groupIDs) != 0 || s.Snapshot().Rows["a"].PrinterID != "p1" {
		t.Fatalf("priority: %v %v %+v", err, a.groupIDs, s.Snapshot())
	}
	jobs[0].RequiredPrinterTags["user.tags"] = "&=build_plate_smooth"
	poll("a")
	jobs[0].MaterialAssignments = printago.MaterialAssignments{"0": {{MaterialID: "m"}}}
	poll("a")
	a.snap.Materials["other"] = printago.Material{ID: "other"}
	poll()
	a.snap.Materials["m"] = printago.Material{ID: "m", Type: "PLA"}
	poll("a")
	a.snap.Assignments["x"] = printago.PartMaterialAssignment{PartID: "b", MaterialID: "m"}
	poll("b")
	a.snap.Slots["slot"] = printago.PrinterSlot{ID: "slot", PrinterID: "p1"}
	poll("a", "b")
	p := a.snap.Printers["p1"]
	p.Tags = []string{"new"}
	a.snap.Printers["p1"] = p
	poll("a", "b")
	jobs[0].ParentJobID = &jobs[1].ID
	poll()
	if s.Snapshot().Rows["a"].Status != smartqueue.StatusMerged {
		t.Fatal("merged child still assigned")
	}
	jobs[1].Priority = smartqueue.LowPriority
	poll()
	a.snap.LowKnown, a.snap.LowPriority = true, true
	poll("b")
	a.snap.Generation++
	poll("b")
	jobs[1].CreatedAt = "bad"
	poll()
	a.snap.Pending = nil
	poll()
}

func TestScheduledEvidenceAndReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, s := evidenceQueue(t)
		saveSchedulerState(t, a.statePath, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.Run(ctx)
		synctest.Wait()
		p := a.snap.Printers["p1"]
		p.ConfirmedReady = true
		a.snap.Printers["p1"] = p
		if err := s.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		matches, runs := len(a.groupIDs), a.runCalls
		a.mu.Unlock()
		if matches != 1 || runs != 1 {
			t.Fatalf("ready matches=%d dispatches=%d", matches, runs)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if len(a.groupIDs) != 2 || len(a.troubleIDs) != 4 {
			t.Fatalf("scheduled calls %v", a.calls)
		}
	})
}

func TestMatchingSurvivesConcurrentDisplayChange(t *testing.T) {
	a, s := evidenceQueue(t)
	a.afterMatch = func() {
		a.snap.Revision++
		a.snap.Pending = slices.Clone(a.snap.Pending)
		a.snap.Pending[0].Label = "renamed"
	}
	if err := s.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot(); p != nil && len(p.Rows) > 0 {
		t.Fatalf("published superseded plan %+v", p)
	}
	a.afterMatch = nil
	if err := s.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(a.groupIDs) != 1 || len(a.troubleIDs) != 2 || len(s.Snapshot().Rows) != 2 {
		t.Fatalf("matching %v troubleshooting %v plan %+v", a.groupIDs, a.troubleIDs, s.Snapshot())
	}
}

func TestDiscardMatchingDuringChange(t *testing.T) {
	a, s := evidenceQueue(t)
	a.afterMatch = func() { a.snap.Revision++; a.snap.Pending = nil }
	if err := s.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot(); p != nil && len(p.Rows) > 0 {
		t.Fatalf("stale rows %+v", p)
	}
}

type delayedReadyAPI struct {
	*enableAPI
	release chan struct{}
}

func (a *delayedReadyAPI) ConfirmPrinterReady(context.Context, string, bool) error {
	<-a.release
	return nil
}

func TestDelayedReadyDoesNotDispatch(t *testing.T) {
	for _, echo := range []bool{true, false} {
		t.Run(fmt.Sprintf("echo=%t", echo), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, s := evidenceQueue(t)
				saveSchedulerState(t, a.statePath, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
				api := &delayedReadyAPI{a.enableAPI, make(chan struct{})}
				store := printago.NewStore(api)
				go store.Run(t.Context())
				store.RefreshPrinters(t.Context())
				poll := func() {
					a.snap.Printers = store.Printers()
					a.snap.Revision++
					if err := s.Poll(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				poll()
				done := make(chan error, 1)
				go func() { done <- store.ConfirmPrinterReady(t.Context(), "p1", true) }()
				synctest.Wait()
				update := func(ready bool) {
					msg := fmt.Sprintf(`{"action":"UPDATE","entityType":"printers","changes":{"p1":{"confirmedReady":{"new":%t}}}}`, ready)
					if err := store.Apply("stores/store-1/entities/printers", []byte(msg)); err != nil {
						t.Fatal(err)
					}
				}
				if echo {
					update(true)
				}
				update(false)
				close(api.release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				poll()
				if a.runCalls != 0 || a.snap.Printers["p1"].ConfirmedReady {
					t.Fatalf("late PATCH changed readiness, dispatches=%d", a.runCalls)
				}
				update(true)
				poll()
				if a.runCalls != 1 {
					t.Fatalf("real readiness dispatches=%d", a.runCalls)
				}
			})
		})
	}
}
