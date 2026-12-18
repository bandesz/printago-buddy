package smartqueue_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestSnapshotReturnsNilBeforePublish(t *testing.T) {
	var cache smartqueue.PlanCache

	if got := cache.Snapshot(); got != nil {
		t.Fatalf("Snapshot() = %#v, want a nil plan", got)
	}
}

func TestSnapshotCopyDoesNotChangePublishedPlan(t *testing.T) {
	var cache smartqueue.PlanCache
	published := smartqueue.Plan{
		Enabled: true,
		Err:     "poll failed",
		Rows: map[string]smartqueue.Row{
			"job-1": {PrinterID: "p1", PrinterName: "Alpha", Status: "assigned"},
			"job-2": {Status: "waiting"},
		},
	}
	cache.Publish(published)

	snap := cache.Snapshot()
	if snap == nil || !snap.Enabled || snap.Err != "poll failed" || snap.Rows["job-1"].PrinterName != "Alpha" {
		t.Fatalf("Snapshot() = %#v, want a copy of the published plan", snap)
	}
	snap.Enabled = false
	snap.Err = "changed"
	snap.Rows["job-1"] = smartqueue.Row{PrinterID: "other", PrinterName: "changed", Status: "incompatible"}
	delete(snap.Rows, "job-2")
	snap.Rows["job-3"] = smartqueue.Row{Status: "merged"}
	published.Enabled = false
	published.Err = "changed"
	published.Rows["job-1"] = smartqueue.Row{Status: "unreadable"}
	delete(published.Rows, "job-2")

	got := cache.Snapshot()
	if got == nil {
		t.Fatal("Snapshot() = nil, want the published plan")
	}
	if !got.Enabled || got.Err != "poll failed" {
		t.Errorf("plan = enabled %v err %q, want enabled true and %q", got.Enabled, got.Err, "poll failed")
	}
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %#v, want the two published rows", got.Rows)
	}
	wantJob1 := smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned"}
	if got.Rows["job-1"] != wantJob1 {
		t.Errorf("job-1 = %+v, want %+v", got.Rows["job-1"], wantJob1)
	}
	wantJob2 := smartqueue.Row{Status: "waiting"}
	if got.Rows["job-2"] != wantJob2 {
		t.Errorf("job-2 = %+v, want %+v", got.Rows["job-2"], wantJob2)
	}
}

func TestPlanCachePublishNotifiesWithClone(t *testing.T) {
	var cache smartqueue.PlanCache
	published := smartqueue.Plan{
		Enabled: true,
		Err:     "poll failed",
		Rows: map[string]smartqueue.Row{
			"job-1": {PrinterID: "p1", PrinterName: "Alpha", Status: "assigned"},
			"job-2": {Status: "waiting"},
		},
	}

	var (
		called     bool
		gotEnabled bool
		gotErr     string
		gotRow1    smartqueue.Row
		gotRow2    smartqueue.Row
		gotLen     int
		snapInside *smartqueue.Plan
	)
	cache.SetListener(func(plan *smartqueue.Plan) {
		called = true
		snapInside = cache.Snapshot()
		if plan == nil {
			return
		}
		gotEnabled = plan.Enabled
		gotErr = plan.Err
		gotLen = len(plan.Rows)
		gotRow1 = plan.Rows["job-1"]
		gotRow2 = plan.Rows["job-2"]
		plan.Err = "changed"
		plan.Rows["job-1"] = smartqueue.Row{PrinterID: "other", PrinterName: "changed", Status: "incompatible"}
		delete(plan.Rows, "job-2")
		plan.Rows["job-3"] = smartqueue.Row{Status: "merged"}
	})

	returned := make(chan struct{})
	go func() {
		cache.Publish(published)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Publish timed out; Snapshot inside the listener deadlocks if the cache mutex is still held")
	}
	if !called {
		t.Fatal("Publish did not call the listener")
	}
	if snapInside == nil || !snapInside.Enabled || snapInside.Err != "poll failed" {
		t.Fatalf("Snapshot inside listener = %#v, want the stored plan", snapInside)
	}
	if !gotEnabled || gotErr != "poll failed" || gotLen != 2 {
		t.Fatalf("listener plan = enabled %v err %q rows %d, want the published clone", gotEnabled, gotErr, gotLen)
	}
	wantJob1 := smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned"}
	if gotRow1 != wantJob1 || gotRow2 != (smartqueue.Row{Status: "waiting"}) {
		t.Fatalf("listener rows = job-1 %+v job-2 %+v, want the published clone", gotRow1, gotRow2)
	}

	got := cache.Snapshot()
	if got == nil || !got.Enabled || got.Err != "poll failed" || len(got.Rows) != 2 {
		t.Fatalf("Snapshot() = %#v, want the published plan after the listener mutated its clone", got)
	}
	if got.Rows["job-1"] != wantJob1 {
		t.Errorf("job-1 = %+v, want %+v", got.Rows["job-1"], wantJob1)
	}
	if got.Rows["job-2"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("job-2 = %+v, want waiting", got.Rows["job-2"])
	}
	if _, ok := got.Rows["job-3"]; ok {
		t.Errorf("job-3 = %+v, want it absent from the stored plan", got.Rows["job-3"])
	}
}

func TestPlanCacheNilListenerLeavesPublishAndSnapshot(t *testing.T) {
	var bare smartqueue.PlanCache
	bare.Publish(smartqueue.Plan{Enabled: true, Err: "plain"})
	if snap := bare.Snapshot(); snap == nil || !snap.Enabled || snap.Err != "plain" {
		t.Fatalf("Snapshot() = %#v, want the plan published with no listener set", snap)
	}

	var cache smartqueue.PlanCache
	var calls int
	cache.SetListener(func(*smartqueue.Plan) {
		calls++
	})
	cache.Publish(smartqueue.Plan{Err: "first"})
	if calls != 1 {
		t.Fatalf("Publish calls = %d, want 1", calls)
	}

	cache.SetListener(nil)
	cache.Publish(smartqueue.Plan{
		Enabled: false,
		Err:     "second",
		Rows: map[string]smartqueue.Row{
			"job-1": {Status: "waiting"},
		},
	})
	if calls != 1 {
		t.Fatalf("Publish with a nil listener calls = %d, want 1", calls)
	}
	got := cache.Snapshot()
	if got == nil || got.Enabled || got.Err != "second" || len(got.Rows) != 1 {
		t.Fatalf("Snapshot() = %#v, want the plan published after SetListener(nil)", got)
	}
	if got.Rows["job-1"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("job-1 = %+v, want waiting", got.Rows["job-1"])
	}
}

func TestBuildPlanAssignedUsesPrinterName(t *testing.T) {
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("job-1", []string{"job-1"}, "p1")},
	))

	want := smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}
	if plan.Rows["job-1"] != want {
		t.Errorf("row = %+v, want %+v", plan.Rows["job-1"], want)
	}
}

func TestBuildPlanAssignedMissingNameUsesPrinterID(t *testing.T) {
	cases := []struct {
		name  string
		names map[string]string
	}{
		{name: "empty", names: map[string]string{"p1": ""}},
		{name: "absent", names: map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := smartqueue.BuildPlan(planInput(
				[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
				tc.names,
				[]smartqueue.PlanGroup{matchedGroup("job-1", []string{"job-1"}, "p1")},
			))

			want := smartqueue.Row{PrinterID: "p1", PrinterName: "p1", Status: "assigned", Order: 1}
			if plan.Rows["job-1"] != want {
				t.Errorf("row = %+v, want %+v", plan.Rows["job-1"], want)
			}
		})
	}
}

func TestBuildPlanWaitingWhenMatchIsLost(t *testing.T) {
	// Younger is first, so an equal-weight tie would assign the younger job.
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{
			job("young", 100, ago(0)),
			job("old", 100, ago(2*time.Hour)),
		},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("young", []string{"young", "old"}, "p1")},
	))

	if plan.Rows["old"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("old = %+v, want assigned to Alpha", plan.Rows["old"])
	}
	if plan.Rows["young"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("young = %+v, want waiting", plan.Rows["young"])
	}
}

func TestBuildPlanIgnoresBuildPlate(t *testing.T) {
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{{
			MemberIDs:        []string{"job-1"},
			RepresentativeID: "job-1",
			Verdicts: []smartqueue.Verdict{{
				PrinterID:        "p1",
				FirstFailedCheck: "tags-match",
			}},
			Checks: map[string][]smartqueue.Check{
				"p1": {{
					Code:   "tags-match",
					Passed: false,
					Comparisons: []smartqueue.Comparison{{
						Key:         "build_plate_textured",
						Requirement: "build_plate_textured",
						Matched:     false,
					}},
				}},
			},
		}},
	))

	want := smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}
	if plan.Rows["job-1"] != want {
		t.Errorf("row = %+v, want %+v", plan.Rows["job-1"], want)
	}
}

func TestBuildPlanUserTagsPlate(t *testing.T) {
	group := smartqueue.PlanGroup{
		MemberIDs:        []string{"job-1"},
		RepresentativeID: "job-1",
		Verdicts: []smartqueue.Verdict{{
			PrinterID:        "p1",
			FirstFailedCheck: "tags-match",
		}},
		Checks: map[string][]smartqueue.Check{
			"p1": {{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{{
					Key:         "user.tags",
					Requirement: "&=build_plate_textured|nozzle_0.4",
					Matched:     false,
				}},
			}},
		},
	}
	jobs := []smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))}
	names := map[string]string{"p1": "Alpha"}

	t.Run("omits nozzle", func(t *testing.T) {
		in := planInput(jobs, names, []smartqueue.PlanGroup{group})
		in.PrinterTags = map[string][]string{"p1": {"build_plate_textured"}}

		plan := smartqueue.BuildPlan(in)

		if plan.Rows["job-1"] != (smartqueue.Row{Status: "incompatible"}) {
			t.Errorf("row = %+v, want incompatible", plan.Rows["job-1"])
		}
	})

	t.Run("nozzle without plate", func(t *testing.T) {
		in := planInput(jobs, names, []smartqueue.PlanGroup{group})
		in.PrinterTags = map[string][]string{"p1": {"nozzle_0.4"}}

		plan := smartqueue.BuildPlan(in)

		want := smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}
		if plan.Rows["job-1"] != want {
			t.Errorf("row = %+v, want %+v", plan.Rows["job-1"], want)
		}
	})
}

func TestBuildPlanPrefersMatchingPlate(t *testing.T) {
	// Beta is listed first, so the weight matching assigns Beta.
	in := planInput(
		[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
		map[string]string{"Alpha": "Alpha", "Beta": "Beta"},
		[]smartqueue.PlanGroup{
			plateGroup("job-1", []string{"job-1"}, []string{"Beta", "Alpha"}, "build_plate_textured"),
		},
	)
	in.PrinterTags = map[string][]string{
		"Alpha": {"build_plate_textured"},
		"Beta":  {"build_plate_smooth"},
	}

	plan := smartqueue.BuildPlan(in)

	want := smartqueue.Row{PrinterID: "Alpha", PrinterName: "Alpha", Status: "assigned", Order: 1}
	if plan.Rows["job-1"] != want {
		t.Errorf("job-1 = %+v, want %+v", plan.Rows["job-1"], want)
	}
}

func TestBuildPlanPlateDoesNotTakeOnlyPrinter(t *testing.T) {
	in := planInput(
		[]smartqueue.PlanJob{
			job("older", 100, ago(2*time.Hour)),
			job("younger", 100, ago(time.Hour)),
		},
		map[string]string{"Alpha": "Alpha", "Beta": "Beta"},
		[]smartqueue.PlanGroup{
			plateGroup("older", []string{"older"}, []string{"Alpha", "Beta"}, "build_plate_textured"),
			plateGroup("younger", []string{"younger"}, []string{"Alpha"}),
		},
	)
	in.PrinterTags = map[string][]string{
		"Alpha": {"build_plate_textured"},
	}

	plan := smartqueue.BuildPlan(in)

	if plan.Rows["younger"] != (smartqueue.Row{PrinterID: "Alpha", PrinterName: "Alpha", Status: "assigned", Order: 2}) {
		t.Errorf("younger = %+v, want assigned to Alpha", plan.Rows["younger"])
	}
	if plan.Rows["older"] != (smartqueue.Row{PrinterID: "Beta", PrinterName: "Beta", Status: "assigned", Order: 1}) {
		t.Errorf("older = %+v, want assigned to Beta", plan.Rows["older"])
	}
	in.Groups[0].Verdicts = in.Groups[0].Verdicts[:1]
	plan = smartqueue.BuildPlan(in)
	assertOrder(t, plan, "older", smartqueue.StatusAssigned, 1)
	assertOrder(t, plan, "younger", smartqueue.StatusWaiting, 0)
}

func TestBuildPlanEachJobKeepsItsPlate(t *testing.T) {
	// Beta is listed first, so the weight matching gives Beta to the older job.
	// newest is lightest and has the most plate tokens on Alpha, so a second
	// pass over every job would take Alpha from the older job.
	in := planInput(
		[]smartqueue.PlanJob{
			job("older", 100, ago(3*time.Hour)),
			job("younger", 100, ago(2*time.Hour)),
			job("newest", 100, ago(time.Hour)),
		},
		map[string]string{"Alpha": "Alpha", "Beta": "Beta"},
		[]smartqueue.PlanGroup{
			plateGroup("older", []string{"older"}, []string{"Beta", "Alpha"}, "build_plate_textured"),
			plateGroup("younger", []string{"younger"}, []string{"Beta", "Alpha"}, "build_plate_smooth"),
			plateGroup("newest", []string{"newest"}, []string{"Beta", "Alpha"}, "build_plate_a", "build_plate_b", "build_plate_c"),
		},
	)
	in.PrinterTags = map[string][]string{
		"Alpha": {"build_plate_textured", "build_plate_a", "build_plate_b", "build_plate_c"},
		"Beta":  {"build_plate_smooth"},
	}

	plan := smartqueue.BuildPlan(in)

	if plan.Rows["older"] != (smartqueue.Row{PrinterID: "Alpha", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("older = %+v, want assigned to Alpha", plan.Rows["older"])
	}
	if plan.Rows["younger"] != (smartqueue.Row{PrinterID: "Beta", PrinterName: "Beta", Status: "assigned", Order: 2}) {
		t.Errorf("younger = %+v, want assigned to Beta", plan.Rows["younger"])
	}
	if plan.Rows["newest"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("newest = %+v, want waiting", plan.Rows["newest"])
	}
}

func TestBuildPlanEarlierJobGetsSharedPlate(t *testing.T) {
	// Beta is listed first, so the weight matching gives Beta to the older job.
	// The younger job is the representative, so both members must take its plate token.
	in := planInput(
		[]smartqueue.PlanJob{
			job("older", 100, ago(2*time.Hour)),
			job("younger", 100, ago(time.Hour)),
		},
		map[string]string{"Alpha": "Alpha", "Beta": "Beta"},
		[]smartqueue.PlanGroup{
			{
				MemberIDs:        []string{"older", "younger"},
				RepresentativeID: "younger",
				Verdicts: []smartqueue.Verdict{
					{PrinterID: "Beta", Matched: true},
					{PrinterID: "Alpha", Matched: true},
				},
				Checks: map[string][]smartqueue.Check{
					"Alpha": {{
						Code: "tags-match",
						Comparisons: []smartqueue.Comparison{{
							Key:         "user.tags",
							Requirement: "&=build_plate_textured|nozzle_0.4",
							Matched:     false,
						}},
					}},
					"Beta": {{
						Code: "tags-match",
						Comparisons: []smartqueue.Comparison{{
							Key:         "user.tags",
							Requirement: "&=build_plate_textured|nozzle_0.4",
							Matched:     false,
						}},
					}},
				},
			},
		},
	)
	in.PrinterTags = map[string][]string{
		"Alpha": {"build_plate_textured", "nozzle_0.4"},
		"Beta":  {"nozzle_0.4"},
	}

	plan := smartqueue.BuildPlan(in)

	if plan.Rows["older"] != (smartqueue.Row{PrinterID: "Alpha", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("older = %+v, want assigned to Alpha", plan.Rows["older"])
	}
	if plan.Rows["younger"] != (smartqueue.Row{PrinterID: "Beta", PrinterName: "Beta", Status: "assigned", Order: 2}) {
		t.Errorf("younger = %+v, want assigned to Beta", plan.Rows["younger"])
	}
}

func TestBuildPlanIncompatibleWhenNoEdge(t *testing.T) {
	t.Run("material-match", func(t *testing.T) {
		plan := smartqueue.BuildPlan(planInput(
			[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
			map[string]string{"p1": "Alpha"},
			[]smartqueue.PlanGroup{{
				MemberIDs:        []string{"job-1"},
				RepresentativeID: "job-1",
				Verdicts: []smartqueue.Verdict{{
					PrinterID:        "p1",
					Matched:          false,
					Compatible:       true,
					FirstFailedCheck: "material-match",
				}},
			}},
		))

		if plan.Rows["job-1"] != (smartqueue.Row{Status: "incompatible"}) {
			t.Errorf("row = %+v, want incompatible", plan.Rows["job-1"])
		}
	})

	t.Run("tags-match blocked by checks", func(t *testing.T) {
		plan := smartqueue.BuildPlan(planInput(
			[]smartqueue.PlanJob{job("job-1", 100, ago(time.Hour))},
			map[string]string{"p1": "Alpha"},
			[]smartqueue.PlanGroup{{
				MemberIDs:        []string{"job-1"},
				RepresentativeID: "job-1",
				Verdicts: []smartqueue.Verdict{{
					PrinterID:        "p1",
					FirstFailedCheck: "tags-match",
				}},
				Checks: map[string][]smartqueue.Check{
					"p1": {{
						Code: "tags-match",
						Comparisons: []smartqueue.Comparison{{
							Key:     "filament.type",
							Matched: false,
						}},
					}},
				},
			}},
		))

		if plan.Rows["job-1"] != (smartqueue.Row{Status: "incompatible"}) {
			t.Errorf("row = %+v, want incompatible", plan.Rows["job-1"])
		}
	})
}

func TestBuildPlanMergedJobIsNotAVertex(t *testing.T) {
	cases := []struct {
		name      string
		createdAt string
	}{
		{name: "parseable", createdAt: ago(2 * time.Hour)},
		{name: "unparseable", createdAt: "not-a-timestamp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The child is older and listed first, so a vertex would take the printer.
			plan := smartqueue.BuildPlan(planInput(
				[]smartqueue.PlanJob{
					{ID: "child", ParentJobID: "parent", Priority: 100, CreatedAt: tc.createdAt},
					job("managed", 100, ago(0)),
				},
				map[string]string{"p1": "Alpha"},
				[]smartqueue.PlanGroup{matchedGroup("child", []string{"child", "managed"}, "p1")},
			))

			if plan.Rows["child"] != (smartqueue.Row{Status: "merged"}) {
				t.Errorf("child = %+v, want merged", plan.Rows["child"])
			}
			if plan.Rows["managed"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
				t.Errorf("managed = %+v, want assigned to Alpha", plan.Rows["managed"])
			}
		})
	}
}

func TestBuildPlanUnreadableJobIsNotAVertex(t *testing.T) {
	// Listed first with an edge. A vertex would take the only printer or land on waiting.
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{
			job("bad", 100, "not-a-timestamp"),
			job("good", 100, ago(0)),
		},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("bad", []string{"bad", "good"}, "p1")},
	))

	if plan.Rows["bad"] != (smartqueue.Row{Status: "unreadable"}) {
		t.Errorf("bad = %+v, want unreadable", plan.Rows["bad"])
	}
	if plan.Rows["good"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("good = %+v, want assigned to Alpha", plan.Rows["good"])
	}
}

func TestBuildPlanGroupMembersShareEdgesAndKeepAges(t *testing.T) {
	// The representative is younger and listed first. Its verdict is the only edge source.
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{
			job("rep", 100, ago(0)),
			job("old", 100, ago(2*time.Hour)),
		},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("rep", []string{"rep", "old"}, "p1")},
	))

	if plan.Rows["old"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("old = %+v, want assigned to Alpha", plan.Rows["old"])
	}
	if plan.Rows["rep"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("rep = %+v, want waiting", plan.Rows["rep"])
	}
}

func TestBuildPlanPrioritizedMemberKeepsItsMark(t *testing.T) {
	plan := smartqueue.BuildPlan(prioritizedInput(
		[]smartqueue.PlanJob{
			job("old", 100, ago(2*time.Hour)),
			job("young", 100, ago(0)),
		},
		map[string]struct{}{"young": {}},
	))

	if plan.Rows["young"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("young = %+v, want assigned to Alpha", plan.Rows["young"])
	}
	if plan.Rows["old"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("old = %+v, want waiting", plan.Rows["old"])
	}
}

func TestBuildPlanSkipsLowPriorityWhenLaneIsOff(t *testing.T) {
	in := planInput(
		[]smartqueue.PlanJob{job("low", 1000, ago(0))},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("low", []string{"low"}, "p1")},
	)
	in.SkipLowPriority = true
	plan := smartqueue.BuildPlan(in)
	if plan.Rows["low"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("skipped low = %+v, want waiting", plan.Rows["low"])
	}

	on := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{job("low", 1000, ago(0))},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("low", []string{"low"}, "p1")},
	))
	if on.Rows["low"].Status != "assigned" || on.Rows["low"].PrinterID != "p1" {
		t.Errorf("enabled low = %+v, want assigned to p1", on.Rows["low"])
	}
}

func TestBuildPlanLowPriorityWaitsForNormal(t *testing.T) {
	plan := smartqueue.BuildPlan(planInput(
		[]smartqueue.PlanJob{
			job("low", 1000, ago(2*time.Hour)),
			job("normal", 100, ago(0)),
		},
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("low", []string{"low", "normal"}, "p1")},
	))

	if plan.Rows["normal"] != (smartqueue.Row{PrinterID: "p1", PrinterName: "Alpha", Status: "assigned", Order: 1}) {
		t.Errorf("normal = %+v, want assigned to Alpha", plan.Rows["normal"])
	}
	if plan.Rows["low"] != (smartqueue.Row{Status: "waiting"}) {
		t.Errorf("low = %+v, want waiting", plan.Rows["low"])
	}
}

func TestBuildPlanOrder(t *testing.T) {
	t.Run("prioritized before older", func(t *testing.T) {
		members := []string{"a-pri", "m-pri", "m-old", "a-young", "b-young", "z-new"}
		printers := []string{"p1", "p2", "p3", "p4", "p5"}
		in := planInput(
			[]smartqueue.PlanJob{
				job("a-pri", 1, ago(30*time.Minute)),
				job("m-pri", 50, ago(30*time.Minute)),
				job("m-old", 100, ago(3*time.Hour)),
				job("a-young", 100, ago(time.Hour)),
				job("b-young", 100, ago(time.Hour)),
				job("z-new", 100, ago(0)),
			},
			map[string]string{"p1": "p1", "p2": "p2", "p3": "p3", "p4": "p4", "p5": "p5"},
			[]smartqueue.PlanGroup{plateGroup("a-pri", members, printers)},
		)
		in.Prioritized = map[string]struct{}{"a-pri": {}, "m-pri": {}}

		plan := smartqueue.BuildPlan(in)

		assertOrder(t, plan, "a-pri", "assigned", 1)
		assertOrder(t, plan, "m-pri", "assigned", 2)
		assertOrder(t, plan, "m-old", "assigned", 3)
		assertOrder(t, plan, "a-young", "assigned", 4)
		assertOrder(t, plan, "b-young", "assigned", 5)
		assertOrder(t, plan, "z-new", "waiting", 0)
	})

	t.Run("one printer", func(t *testing.T) {
		plan := smartqueue.BuildPlan(prioritizedInput(
			[]smartqueue.PlanJob{
				job("old", 100, ago(2*time.Hour)),
				job("young", 100, ago(0)),
			},
			map[string]struct{}{"young": {}},
		))

		assertOrder(t, plan, "young", "assigned", 1)
		assertOrder(t, plan, "old", "waiting", 0)
	})

	t.Run("low after normal", func(t *testing.T) {
		members := []string{"normal", "z-low", "a-low", "b-low"}
		printers := []string{"p1", "p2", "p3", "p4"}
		in := planInput(
			[]smartqueue.PlanJob{
				job("normal", 100, ago(0)),
				job("z-low", 1000, ago(0)),
				job("a-low", 1000, ago(2*time.Hour)),
				job("b-low", 1000, ago(2*time.Hour)),
			},
			map[string]string{"p1": "p1", "p2": "p2", "p3": "p3", "p4": "p4"},
			[]smartqueue.PlanGroup{plateGroup("normal", members, printers)},
		)
		in.Prioritized = map[string]struct{}{"z-low": {}}

		plan := smartqueue.BuildPlan(in)

		assertOrder(t, plan, "normal", "assigned", 1)
		assertOrder(t, plan, "z-low", "assigned", 2)
		assertOrder(t, plan, "a-low", "assigned", 3)
		assertOrder(t, plan, "b-low", "assigned", 4)
	})

	t.Run("skips unassigned", func(t *testing.T) {
		plan := smartqueue.BuildPlan(planInput(
			[]smartqueue.PlanJob{
				job("bad", 100, "not-a-timestamp"),
				{ID: "child", ParentJobID: "parent", Priority: 100, CreatedAt: ago(3 * time.Hour)},
				job("waiting", 100, ago(0)),
				job("good", 100, ago(2*time.Hour)),
				job("alone", 100, ago(time.Hour)),
			},
			map[string]string{"p1": "Alpha"},
			[]smartqueue.PlanGroup{matchedGroup("good", []string{"good", "waiting", "bad", "child"}, "p1")},
		))

		assertOrder(t, plan, "good", "assigned", 1)
		assertOrder(t, plan, "waiting", "waiting", 0)
		assertOrder(t, plan, "alone", "incompatible", 0)
		assertOrder(t, plan, "child", "merged", 0)
		assertOrder(t, plan, "bad", "unreadable", 0)
	})

	t.Run("skip low priority", func(t *testing.T) {
		in := planInput(
			[]smartqueue.PlanJob{
				job("normal", 100, ago(time.Hour)),
				job("low", 1000, ago(2*time.Hour)),
			},
			map[string]string{"p1": "Alpha", "p2": "Beta"},
			[]smartqueue.PlanGroup{plateGroup("normal", []string{"normal", "low"}, []string{"p1", "p2"})},
		)
		in.SkipLowPriority = true

		plan := smartqueue.BuildPlan(in)

		assertOrder(t, plan, "normal", "assigned", 1)
		assertOrder(t, plan, "low", "waiting", 0)
	})

	t.Run("snapshot", func(t *testing.T) {
		in := planInput(
			[]smartqueue.PlanJob{
				job("older", 100, ago(2*time.Hour)),
				job("young", 100, ago(0)),
			},
			map[string]string{"p1": "Alpha", "p2": "Beta"},
			[]smartqueue.PlanGroup{plateGroup("older", []string{"older", "young"}, []string{"p1", "p2"})},
		)
		in.Prioritized = map[string]struct{}{"young": {}}
		plan := smartqueue.BuildPlan(in)

		var cache smartqueue.PlanCache
		cache.Publish(plan)
		snap := cache.Snapshot()
		if snap == nil {
			t.Fatal("Snapshot() = nil, want the published plan")
		}
		if snap.Rows["young"].Order != plan.Rows["young"].Order || snap.Rows["older"].Order != plan.Rows["older"].Order {
			t.Errorf("snapshot young %d older %d, want stored %d and %d", snap.Rows["young"].Order, snap.Rows["older"].Order, plan.Rows["young"].Order, plan.Rows["older"].Order)
		}
		assertOrder(t, *snap, "young", "assigned", 1)
		assertOrder(t, *snap, "older", "assigned", 2)
	})
}

func assertOrder(t *testing.T, plan smartqueue.Plan, id string, status smartqueue.Status, order int) {
	t.Helper()
	got := plan.Rows[id]
	if got.Status != status || got.Order != order {
		t.Errorf("%s = status %s order %d, want status %s order %d", id, got.Status, got.Order, status, order)
	}
}

func planInput(jobs []smartqueue.PlanJob, names map[string]string, groups []smartqueue.PlanGroup) smartqueue.PlanInput {
	return smartqueue.PlanInput{
		Jobs:         jobs,
		PrinterNames: names,
		Groups:       groups,
		HalfLife:     time.Hour,
		Now:          planNow,
	}
}

func prioritizedInput(jobs []smartqueue.PlanJob, prioritized map[string]struct{}) smartqueue.PlanInput {
	in := planInput(
		jobs,
		map[string]string{"p1": "Alpha"},
		[]smartqueue.PlanGroup{matchedGroup("old", []string{"old", "young"}, "p1")},
	)
	in.Prioritized = prioritized
	return in
}

func job(id string, priority int, createdAt string) smartqueue.PlanJob {
	return smartqueue.PlanJob{ID: id, Priority: priority, CreatedAt: createdAt}
}

func matchedGroup(representative string, members []string, printerID string) smartqueue.PlanGroup {
	return smartqueue.PlanGroup{
		MemberIDs:        members,
		RepresentativeID: representative,
		Verdicts: []smartqueue.Verdict{{
			PrinterID: printerID,
			Matched:   true,
		}},
	}
}

// plateGroup lists printers in verdict order. plateKeys are comparison keys
// on every printer, shared by every member.
func plateGroup(representative string, members []string, printers []string, plateKeys ...string) smartqueue.PlanGroup {
	verdicts := make([]smartqueue.Verdict, len(printers))
	checks := make(map[string][]smartqueue.Check, len(printers))
	comparisons := make([]smartqueue.Comparison, len(plateKeys))
	for i, key := range plateKeys {
		comparisons[i] = smartqueue.Comparison{
			Key:         key,
			Requirement: key,
			Matched:     false,
		}
	}
	for i, printerID := range printers {
		verdicts[i] = smartqueue.Verdict{PrinterID: printerID, Matched: true}
		if len(comparisons) > 0 {
			checks[printerID] = []smartqueue.Check{{
				Code:        "tags-match",
				Passed:      false,
				Comparisons: comparisons,
			}}
		}
	}
	return smartqueue.PlanGroup{
		MemberIDs:        members,
		RepresentativeID: representative,
		Verdicts:         verdicts,
		Checks:           checks,
	}
}

var planNow = time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)

func ago(age time.Duration) string {
	return planNow.Add(-age).Format(time.RFC3339)
}

func TestBuildPlanAlternatingPathAcrossLanes(t *testing.T) {
	in := planInput([]smartqueue.PlanJob{
		job("low", 1000, ago(3*time.Hour)),
		job("normal", 100, ago(2*time.Hour)),
		job("marked", 100, ago(time.Hour)),
	}, nil, []smartqueue.PlanGroup{
		plateGroup("marked", []string{"marked"}, []string{"A", "B"}, "build_plate_textured"),
		plateGroup("normal", []string{"normal"}, []string{"B", "C"}),
		matchedGroup("low", []string{"low"}, "A"),
	})
	in.Prioritized = map[string]struct{}{"marked": {}}
	in.PrinterTags = map[string][]string{"A": {"build_plate_textured"}}
	plan := smartqueue.BuildPlan(in)
	for i, id := range []string{"marked", "normal", "low"} {
		assertOrder(t, plan, id, smartqueue.StatusAssigned, i+1)
		if got, want := plan.Rows[id].PrinterID, []string{"B", "C", "A"}[i]; got != want {
			t.Errorf("%s assigned %q, want %q", id, got, want)
		}
	}
}

func TestBuildPlanOldestThenIDAtCapacity(t *testing.T) {
	in := planInput([]smartqueue.PlanJob{
		job("b", 100, "1800-01-01T00:00:00Z"),
		job("a", 100, "1800-01-01T01:00:00+01:00"),
		job("z", 100, "1799-12-31T23:59:59.999999999Z"),
	}, nil, []smartqueue.PlanGroup{
		plateGroup("b", []string{"b", "a", "z"}, []string{"A", "B"}),
	})
	plan := smartqueue.BuildPlan(in)
	assertOrder(t, plan, "z", smartqueue.StatusAssigned, 1)
	assertOrder(t, plan, "a", smartqueue.StatusAssigned, 2)
	assertOrder(t, plan, "b", smartqueue.StatusWaiting, 0)
}

// The fixture is in expected queue order. Enumerate every partial matching,
// ranking by selected jobs, total plate count, individual counts, then IDs.
func exhaustivePlacement(in smartqueue.PlanInput) []string {
	n := len(in.Jobs)
	current := make([]string, n)
	score := make([]int, 3*n+1)
	var best []string
	var high []int
	var visit func(int)
	visit = func(i int) {
		if i == n {
			if slices.Compare(score, high) > 0 {
				best = slices.Clone(current)
				high = slices.Clone(score)
			}
			return
		}
		visit(i + 1)
		if in.SkipLowPriority && in.Jobs[i].Priority == 1000 {
			return
		}
		for _, v := range in.Groups[i].Verdicts {
			id := v.PrinterID
			if slices.Contains(current[:i], id) {
				continue
			}
			count := 0
			for plate := range in.Jobs[i].RequiredTags {
				if slices.Contains(in.PrinterTags[id], plate) {
					count++
				}
			}
			current[i] = id
			score[i] = 1
			score[n] += count
			score[n+1+i] = count
			score[2*n+1+i] = -int(id[0])
			visit(i + 1)
			current[i] = ""
			score[n] -= count
			score[i], score[n+1+i], score[2*n+1+i] = 0, 0, 0
		}
	}
	visit(0)
	return best
}

func TestBuildPlanExhaustivePlacement(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 3)) // #nosec G404 -- fixed seed for reproducible graph fixtures
	for trial := range 500 {
		in := smartqueue.PlanInput{
			Jobs: []smartqueue.PlanJob{
				job("z", 100, ago(time.Hour)),
				job("a", 100, "1200-01-01T00:00:00Z"),
				job("b", 100, "1200-01-01T00:00:00Z"),
				job("y", 1000, ago(time.Hour)),
				job("c", 1000, ago(2*time.Hour)),
			},
			Prioritized:     map[string]struct{}{"z": {}, "y": {}},
			SkipLowPriority: trial%2 == 0,
			PrinterTags:     map[string][]string{"A": {"build_plate_a", "build_plate_b"}, "B": {"build_plate_b"}, "C": {"build_plate_c"}, "D": {}},
		}
		ids := make([]string, len(in.Jobs))
		for i, j := range in.Jobs {
			ids[i] = j.ID
			tags := map[string]string{}
			for _, tag := range []string{"build_plate_a", "build_plate_b", "build_plate_c"} {
				if rng.IntN(2) == 0 {
					tags[tag] = tag
				}
			}
			in.Jobs[i].RequiredTags = tags
			var printers []string
			for _, p := range []string{"A", "B", "C", "D"} {
				if rng.IntN(3) != 0 {
					printers = append(printers, p)
				}
			}
			in.Groups = append(in.Groups, plateGroup(j.ID, []string{j.ID}, printers))
		}
		want := exhaustivePlacement(in)
		for range 2 {
			rng.Shuffle(len(ids), func(i, j int) { in.Jobs[i], in.Jobs[j] = in.Jobs[j], in.Jobs[i] })
			rng.Shuffle(len(ids), func(i, j int) { in.Groups[i], in.Groups[j] = in.Groups[j], in.Groups[i] })
			for _, g := range in.Groups {
				v := g.Verdicts
				rng.Shuffle(len(v), func(i, j int) { v[i], v[j] = v[j], v[i] })
			}
			plan := smartqueue.BuildPlan(in)
			order := 0
			for i, id := range ids {
				number := 0
				if want[i] != "" {
					order++
					number = order
				}
				if row := plan.Rows[id]; row.PrinterID != want[i] || row.Order != number {
					t.Fatalf("trial %d: %v got %v, want %v", trial, ids, plan.Rows, want)
				}
			}
		}
	}
}

func BenchmarkBuildPlan20Printers(b *testing.B) {
	for _, n := range []int{100, 500, 1000, 5000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			in := smartqueue.PlanInput{PrinterTags: map[string][]string{}}
			var printers, members []string
			for i := range 20 {
				id := fmt.Sprintf("p%02d", i)
				printers = append(printers, id)
				if i%2 == 0 {
					in.PrinterTags[id] = []string{"build_plate_a"}
				}
			}
			for i := range n {
				id := fmt.Sprintf("j%04d", i)
				members = append(members, id)
				j := job(id, 100, ago(time.Hour))
				j.RequiredTags = map[string]string{"build_plate_a": "build_plate_a"}
				in.Jobs = append(in.Jobs, j)
			}
			in.Groups = []smartqueue.PlanGroup{plateGroup(members[0], members, printers)}
			for b.Loop() {
				smartqueue.BuildPlan(in)
			}
		})
	}
}
