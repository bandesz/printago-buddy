package web_test

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
	"github.com/bandesz/printago-buddy/internal/web"
)

func onlinePrinter(id string) printago.Printer {
	return printago.Printer{ID: id, Name: id, IsOnline: true}
}

func pendingJob(id string, order int) printago.PrintJob {
	return printago.PrintJob{ID: id, QueueOrder: order}
}

func activeJob(id, status, printerID, started string) printago.PrintJob {
	job := printago.PrintJob{ID: id, Status: status, AssignedPrinterID: ptr(printerID)}
	if started != "" {
		job.PrintingStartedAt = ptr(started)
	}
	return job
}

func matchedGroup(jobID string, printerIDs ...string) smartqueue.PlanGroup {
	verdicts := make([]smartqueue.Verdict, len(printerIDs))
	for i, id := range printerIDs {
		verdicts[i] = smartqueue.Verdict{PrinterID: id, Matched: true}
	}
	return smartqueue.PlanGroup{MemberIDs: []string{jobID}, Verdicts: verdicts}
}

func refusedGroup(jobID string, edged, refused []string) smartqueue.PlanGroup {
	verdicts := make([]smartqueue.Verdict, 0, len(edged)+len(refused))
	for _, id := range edged {
		verdicts = append(verdicts, smartqueue.Verdict{PrinterID: id, Matched: true})
	}
	for _, id := range refused {
		verdicts = append(verdicts, smartqueue.Verdict{PrinterID: id, FirstFailedCheck: "material-match"})
	}
	return smartqueue.PlanGroup{MemberIDs: []string{jobID}, Verdicts: verdicts}
}

func assertCurrentID(t *testing.T, got *printago.PrintJob, wantID string) {
	t.Helper()
	if wantID == "" {
		if got != nil {
			t.Errorf("CurrentJob() = %s, want nil", got.ID)
		}
		return
	}
	if got == nil {
		t.Errorf("CurrentJob() = nil, want %s", wantID)
		return
	}
	if got.ID != wantID {
		t.Errorf("CurrentJob() = %s, want %s", got.ID, wantID)
	}
}

func assertNext(t *testing.T, got map[string]printago.PrintJob, printerID, jobID string) {
	t.Helper()
	job, ok := got[printerID]
	if !ok {
		t.Errorf("printer %s missing, want job %s", printerID, jobID)
		return
	}
	if job.ID != jobID {
		t.Errorf("printer %s job = %s, want %s", printerID, job.ID, jobID)
	}
}

func TestNextJobsSkipsLowPriorityWhenTheQueueIsOff(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1")}
	low := pendingJob("low", 1)
	low.Priority = smartqueue.LowPriority
	pending := []printago.PrintJob{low}
	groups := []smartqueue.PlanGroup{matchedGroup("low", "p1")}
	plan := &smartqueue.Plan{
		Enabled: true,
		Rows: map[string]smartqueue.Row{
			"low": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
		},
	}

	if got := web.NextJobs(printers, pending, nil, plan, groups, false); len(got) != 0 {
		t.Fatalf("plan path = %+v, want no next job", got)
	}
	if got := web.NextJobs(printers, pending, nil, nil, groups, false); len(got) != 0 {
		t.Fatalf("preview path = %+v, want no next job", got)
	}
	got := web.NextJobs(printers, pending, nil, nil, groups, true)
	assertNext(t, got, "p1", "low")
}

func assertNoNext(t *testing.T, got map[string]printago.PrintJob, printerID string) {
	t.Helper()
	if job, ok := got[printerID]; ok {
		t.Errorf("printer %s has job %s, want none", printerID, job.ID)
	}
}

func TestCurrentJobUsesPrintingJobID(t *testing.T) {
	t.Run("failed job in the active collection", func(t *testing.T) {
		printer := printago.Printer{ID: "p1", PrintingJobID: ptr("failed-job")}
		active := []printago.PrintJob{
			{
				ID:                "failed-job",
				Status:            "failed",
				AssignedPrinterID: ptr("other"),
			},
			activeJob("sending", "sending-to-printer", "p1", "2026-12-09T18:00:00Z"),
		}
		got := web.CurrentJob(printer, active)
		if got == nil {
			t.Fatal("CurrentJob() = nil, want failed-job")
		}
		if got.ID != "failed-job" || got.Status != "failed" {
			t.Errorf("CurrentJob() = %s status %s, want failed-job status failed", got.ID, got.Status)
		}
	})

	t.Run("missing id does not fall through", func(t *testing.T) {
		printer := printago.Printer{ID: "p1", PrintingJobID: ptr("gone")}
		active := []printago.PrintJob{
			activeJob("sending", "sending-to-printer", "p1", "2026-12-09T18:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "")
	})

	t.Run("empty id uses status selection", func(t *testing.T) {
		printer := printago.Printer{ID: "p1", PrintingJobID: ptr("")}
		active := []printago.PrintJob{
			activeJob("sending", "sending-to-printer", "p1", "2026-12-09T10:00:00Z"),
			activeJob("printing", "printing", "p1", "2026-12-09T18:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "sending")
	})
}

func TestCurrentJobStatusOrder(t *testing.T) {
	printer := printago.Printer{ID: "p1"}
	paused := activeJob("paused", "paused", "p1", "2026-12-09T18:00:00Z")
	printing := activeJob("printing", "printing", "p1", "2026-12-09T17:00:00Z")
	sending := activeJob("sending", "sending-to-printer", "p1", "2026-12-09T10:00:00Z")
	failed := activeJob("failed", "failed", "p1", "2026-12-09T19:00:00Z")
	queued := activeJob("queued", "queued", "p1", "2026-12-09T19:00:00Z")
	other := activeJob("other-printer", "sending-to-printer", "p2", "2026-12-09T19:00:00Z")

	t.Run("sending-to-printer ahead of printing and paused", func(t *testing.T) {
		active := []printago.PrintJob{paused, printing, sending, failed, queued, other}
		assertCurrentID(t, web.CurrentJob(printer, active), "sending")
	})

	t.Run("printing ahead of paused", func(t *testing.T) {
		active := []printago.PrintJob{paused, printing, failed, other}
		assertCurrentID(t, web.CurrentJob(printer, active), "printing")
	})

	t.Run("paused when it is the only selectable status", func(t *testing.T) {
		active := []printago.PrintJob{paused, failed, queued, other}
		assertCurrentID(t, web.CurrentJob(printer, active), "paused")
	})

	t.Run("failed is not current", func(t *testing.T) {
		assertCurrentID(t, web.CurrentJob(printer, []printago.PrintJob{failed, paused}), "paused")
		assertCurrentID(t, web.CurrentJob(printer, []printago.PrintJob{failed}), "")
	})
}

func TestCurrentJobTieBreak(t *testing.T) {
	printer := printago.Printer{ID: "p1"}

	t.Run("later instant wins", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("z", "printing", "p1", "2026-12-09T16:00:00+02:00"),
			activeJob("a", "printing", "p1", "2026-12-09T15:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "a")
	})

	t.Run("equal instant keeps the greater id", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("a", "printing", "p1", "2026-12-09T14:00:00+02:00"),
			activeJob("z", "printing", "p1", "2026-12-09T12:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "z")
	})

	t.Run("unparseable time loses to a parseable time", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("z", "paused", "p1", "yesterday"),
			activeJob("a", "paused", "p1", "2026-12-09T12:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "a")
	})

	t.Run("nil time loses to a parseable time", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("z", "paused", "p1", ""),
			activeJob("a", "paused", "p1", "2026-12-09T12:00:00Z"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "a")
	})

	t.Run("both unparseable keeps the greater id", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("aaa", "printing", "p1", "nope"),
			activeJob("zzz", "printing", "p1", "still-nope"),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "zzz")
	})

	t.Run("both nil keeps the greater id", func(t *testing.T) {
		active := []printago.PrintJob{
			activeJob("aaa", "printing", "p1", ""),
			activeJob("zzz", "printing", "p1", ""),
		}
		assertCurrentID(t, web.CurrentJob(printer, active), "zzz")
	})
}

func TestNextJobsNilPlanUsesPreview(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
	pending := []printago.PrintJob{pendingJob("late", 10), pendingJob("early", 1)}
	groups := []smartqueue.PlanGroup{
		matchedGroup("early", "p1", "p2"),
		matchedGroup("late", "p1", "p2"),
	}

	got := web.NextJobs(printers, pending, nil, nil, groups, true)

	assertNext(t, got, "p1", "early")
	assertNext(t, got, "p2", "early")
	if len(got) != 2 {
		t.Errorf("len(NextJobs()) = %d, want 2", len(got))
	}
}

func TestNextJobsEnabledPlanWithErrorUsesRows(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
	pending := []printago.PrintJob{pendingJob("preview", 1), pendingJob("assigned", 9)}
	plan := &smartqueue.Plan{
		Enabled: true,
		Err:     "match failed",
		Rows: map[string]smartqueue.Row{
			"assigned": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
		},
	}
	groups := []smartqueue.PlanGroup{matchedGroup("preview", "p1", "p2")}

	got := web.NextJobs(printers, pending, nil, plan, groups, true)

	assertNext(t, got, "p1", "assigned")
	assertNoNext(t, got, "p2")
	if len(got) != 1 {
		t.Errorf("len(NextJobs()) = %d, want 1", len(got))
	}
}

func TestNextJobsEnabledPlanAssignsIdleOnlinePrinter(t *testing.T) {
	idle := onlinePrinter("idle")
	offline := printago.Printer{ID: "offline", Name: "offline"}
	busy := onlinePrinter("busy")
	busy.PrintingJobID = ptr("current")
	printers := []printago.Printer{idle, offline, busy}
	pending := []printago.PrintJob{
		pendingJob("job-idle", 1),
		pendingJob("job-off", 1),
		pendingJob("job-busy", 1),
		pendingJob("job-missing", 1),
	}
	active := []printago.PrintJob{{ID: "current", Status: "printing"}}
	plan := &smartqueue.Plan{
		Enabled: true,
		Rows: map[string]smartqueue.Row{
			"job-idle":    {PrinterID: "idle", Status: smartqueue.StatusAssigned},
			"job-off":     {PrinterID: "offline", Status: smartqueue.StatusAssigned},
			"job-busy":    {PrinterID: "busy", Status: smartqueue.StatusAssigned},
			"job-missing": {PrinterID: "missing", Status: smartqueue.StatusAssigned},
		},
	}

	got := web.NextJobs(printers, pending, active, plan, nil, true)

	assertNext(t, got, "idle", "job-idle")
	assertNoNext(t, got, "offline")
	assertNoNext(t, got, "busy")
	assertNoNext(t, got, "missing")
	if len(got) != 1 {
		t.Errorf("len(NextJobs()) = %d, want 1", len(got))
	}
}

func TestNextJobsEnabledPlanOmitsPrinterWithoutAssignedRow(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2"), onlinePrinter("p3")}
	pending := []printago.PrintJob{pendingJob("job-1", 1), pendingJob("job-2", 2)}
	plan := &smartqueue.Plan{
		Enabled: true,
		Rows: map[string]smartqueue.Row{
			"job-1": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
			"job-2": {PrinterID: "p2", Status: smartqueue.StatusWaiting},
			"ghost": {PrinterID: "p3", Status: smartqueue.StatusAssigned},
		},
	}

	got := web.NextJobs(printers, pending, nil, plan, []smartqueue.PlanGroup{
		matchedGroup("job-1", "p1", "p2", "p3"),
		matchedGroup("job-2", "p1", "p2", "p3"),
	}, true)

	assertNext(t, got, "p1", "job-1")
	assertNoNext(t, got, "p2")
	assertNoNext(t, got, "p3")
	if len(got) != 1 {
		t.Errorf("len(NextJobs()) = %d, want 1", len(got))
	}
}

func TestNextJobsEnabledPlanKeepsLowerQueueOrder(t *testing.T) {
	t.Run("lower queue order", func(t *testing.T) {
		printers := []printago.Printer{onlinePrinter("p1")}
		pending := []printago.PrintJob{pendingJob("job-a", 10), pendingJob("job-z", 2)}
		plan := &smartqueue.Plan{
			Enabled: true,
			Rows: map[string]smartqueue.Row{
				"job-a": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
				"job-z": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
			},
		}

		got := web.NextJobs(printers, pending, nil, plan, nil, true)

		assertNext(t, got, "p1", "job-z")
		if len(got) != 1 {
			t.Errorf("len(NextJobs()) = %d, want 1", len(got))
		}
	})

	t.Run("smaller job id", func(t *testing.T) {
		printers := []printago.Printer{onlinePrinter("p1")}
		pending := []printago.PrintJob{pendingJob("job-b", 4), pendingJob("job-a", 4)}
		plan := &smartqueue.Plan{
			Enabled: true,
			Rows: map[string]smartqueue.Row{
				"job-b": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
				"job-a": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
			},
		}

		got := web.NextJobs(printers, pending, nil, plan, nil, true)

		assertNext(t, got, "p1", "job-a")
	})
}

func TestNextJobsDisabledPlanSharesEarliestJob(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
	pending := []printago.PrintJob{pendingJob("late", 10), pendingJob("early", 1)}
	groups := []smartqueue.PlanGroup{
		matchedGroup("early", "p1", "p2"),
		matchedGroup("late", "p1", "p2"),
	}
	plan := &smartqueue.Plan{
		Enabled: false,
		Rows: map[string]smartqueue.Row{
			"late": {PrinterID: "p1", Status: smartqueue.StatusAssigned},
		},
	}

	got := web.NextJobs(printers, pending, nil, plan, groups, true)

	assertNext(t, got, "p1", "early")
	assertNext(t, got, "p2", "early")
	if len(got) != 2 {
		t.Errorf("len(NextJobs()) = %d, want 2", len(got))
	}
}

func TestNextJobsDisabledPlanPrinterIDEdge(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
	pending := []printago.PrintJob{pendingJob("job-1", 1)}
	group := smartqueue.PlanGroup{
		MemberIDs: []string{"job-1"},
		Verdicts: []smartqueue.Verdict{
			{PrinterID: "p1", FirstFailedCheck: "tags-match"},
			{PrinterID: "p2", FirstFailedCheck: "material-match"},
		},
		Checks: map[string][]smartqueue.Check{
			"p1": {{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{{
					Key:         "printer.id",
					Requirement: "reserved",
					Matched:     false,
				}},
			}},
		},
	}
	plan := &smartqueue.Plan{
		Enabled: false,
		Rows: map[string]smartqueue.Row{
			"job-1": {PrinterID: "p2", Status: smartqueue.StatusAssigned},
		},
	}

	got := web.NextJobs(printers, pending, nil, plan, []smartqueue.PlanGroup{group}, true)

	assertNext(t, got, "p1", "job-1")
	assertNoNext(t, got, "p2")
	if len(got) != 1 {
		t.Errorf("len(NextJobs()) = %d, want 1", len(got))
	}
}

func TestNextJobsLaterJobFillsPrinterWithoutEarlierEdge(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
	pending := []printago.PrintJob{pendingJob("late", 5), pendingJob("early", 1)}
	groups := []smartqueue.PlanGroup{
		refusedGroup("early", []string{"p1"}, []string{"p2"}),
		matchedGroup("late", "p2"),
	}
	plan := &smartqueue.Plan{Enabled: false}

	got := web.NextJobs(printers, pending, nil, plan, groups, true)

	assertNext(t, got, "p1", "early")
	assertNext(t, got, "p2", "late")
}

func TestNextJobsSkipsParentJob(t *testing.T) {
	t.Run("enabled plan", func(t *testing.T) {
		child := pendingJob("child", 1)
		child.ParentJobID = ptr("plate")
		emptyParent := pendingJob("empty-parent", 1)
		emptyParent.ParentJobID = ptr("")
		printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
		pending := []printago.PrintJob{child, pendingJob("real", 5), emptyParent}
		plan := &smartqueue.Plan{
			Enabled: true,
			Rows: map[string]smartqueue.Row{
				"child":        {PrinterID: "p1", Status: smartqueue.StatusAssigned},
				"real":         {PrinterID: "p1", Status: smartqueue.StatusAssigned},
				"empty-parent": {PrinterID: "p2", Status: smartqueue.StatusAssigned},
			},
		}

		got := web.NextJobs(printers, pending, nil, plan, nil, true)

		assertNext(t, got, "p1", "real")
		assertNext(t, got, "p2", "empty-parent")
	})

	t.Run("disabled plan", func(t *testing.T) {
		child := pendingJob("child", 1)
		child.ParentJobID = ptr("plate")
		printers := []printago.Printer{onlinePrinter("p1"), onlinePrinter("p2")}
		pending := []printago.PrintJob{child, pendingJob("real", 2)}
		groups := []smartqueue.PlanGroup{
			matchedGroup("child", "p1", "p2"),
			matchedGroup("real", "p1", "p2"),
		}

		got := web.NextJobs(printers, pending, nil, &smartqueue.Plan{}, groups, true)

		assertNext(t, got, "p1", "real")
		assertNext(t, got, "p2", "real")
	})
}

func TestNextJobsDisabledPlanKeepsSmallerJobID(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1")}
	pending := []printago.PrintJob{pendingJob("job-b", 3), pendingJob("job-a", 3)}
	groups := []smartqueue.PlanGroup{
		matchedGroup("job-b", "p1"),
		matchedGroup("job-a", "p1"),
	}

	got := web.NextJobs(printers, pending, nil, &smartqueue.Plan{}, groups, true)

	assertNext(t, got, "p1", "job-a")
}

func TestNextJobsJobMissingFromGroupsHasNoEdge(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1")}
	pending := []printago.PrintJob{pendingJob("orphan", 1), pendingJob("later", 2)}
	groups := []smartqueue.PlanGroup{matchedGroup("later", "p1")}

	got := web.NextJobs(printers, pending, nil, nil, groups, true)

	assertNext(t, got, "p1", "later")
}

func TestNextJobsDisabledPlanSkipsOfflineAndBusy(t *testing.T) {
	offline := printago.Printer{ID: "offline", Name: "offline"}
	busy := onlinePrinter("busy")
	busy.PrintingJobID = ptr("current")
	idle := onlinePrinter("idle")
	printers := []printago.Printer{offline, busy, idle}
	pending := []printago.PrintJob{pendingJob("early", 1)}
	groups := []smartqueue.PlanGroup{matchedGroup("early", "offline", "busy", "idle")}
	active := []printago.PrintJob{{ID: "current", Status: "failed"}}

	got := web.NextJobs(printers, pending, active, nil, groups, true)

	assertNext(t, got, "idle", "early")
	assertNoNext(t, got, "offline")
	assertNoNext(t, got, "busy")
	if len(got) != 1 {
		t.Errorf("len(NextJobs()) = %d, want 1", len(got))
	}
}

func TestNextJobsDisabledPlanUsesPreviewEdges(t *testing.T) {
	printers := []printago.Printer{onlinePrinter("p1")}
	pending := []printago.PrintJob{pendingJob("job-1", 1)}
	group := smartqueue.PlanGroup{
		MemberIDs: []string{"job-1"},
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
	}

	got := web.NextJobs(printers, pending, nil, nil, []smartqueue.PlanGroup{group}, true)

	assertNext(t, got, "p1", "job-1")
}
