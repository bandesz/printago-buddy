package smartqueue_test

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestTagDiff(t *testing.T) {
	t.Run("offHoldWithoutPrinterIsRemove", func(t *testing.T) {
		hold := map[string]string{
			"filament.type": "PLA",
			"user.tags":     "&=nozzle|buddy-hold",
		}
		comma := map[string]string{"user.tags": "&=foo,buddy-hold"}
		clear := map[string]string{"filament.type": "PETG"}
		jobs := []printago.PrintJob{
			tagJob("held", at(2), nil, hold),
			tagJob("comma", at(1), nil, comma),
			tagJob("clear", at(3), nil, clear),
			tagJob("empty-parent", at(4), strPtr(""), map[string]string{"user.tags": "&=buddy-hold"}),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"held": {Status: smartqueue.StatusAssigned, PrinterID: "printer-9"},
		}}

		adds, removes, pins, skipped := diffJobs(t, false, plan, jobs)

		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, [][]string{{"comma", "held", "empty-parent"}})
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})

	t.Run("offPrinterIDIsClearedPin", func(t *testing.T) {
		withHold := map[string]string{
			"printer.id":    "printer-1",
			"filament.type": "PLA",
			"user.tags":     "&=nozzle|buddy-hold",
			"custom.note":   "keep",
		}
		printerOnly := map[string]string{
			"printer.id":    "printer-2",
			"filament.type": "ABS",
		}
		jobs := []printago.PrintJob{
			tagJob("both", at(2), nil, withHold),
			tagJob("printer", at(1), nil, printerOnly),
		}

		adds, removes, pins, skipped := diffJobs(t, false, smartqueue.Plan{}, jobs)

		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, []smartqueue.PinWrite{
			{ID: "printer", Tags: mustClear(t, printerOnly)},
			{ID: "both", Tags: mustClear(t, withHold)},
		})
		assertSkipped(t, skipped)
	})

	t.Run("onUnassignedOnlyMissingHoldIsAdd", func(t *testing.T) {
		needs := map[string]string{"filament.type": "PLA", "user.tags": "&=nozzle"}
		open := map[string]string{"printer.modelName": "X1 Carbon"}
		parked := map[string]string{"filament.type": "PLA", "user.tags": "&=nozzle|buddy-hold"}
		jobs := []printago.PrintJob{
			tagJob("needs", at(2), nil, needs),
			tagJob("open", at(1), nil, open),
			tagJob("parked", at(3), nil, parked),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"needs":  {Status: smartqueue.StatusWaiting},
			"open":   {Status: smartqueue.StatusIncompatible},
			"parked": {Status: smartqueue.StatusWaiting},
		}}

		adds, removes, pins, skipped := diffJobs(t, true, plan, jobs)

		assertBatches(t, "adds", adds, [][]string{{"open", "needs"}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})

	t.Run("onAssignedDifferenceIsOnePin", func(t *testing.T) {
		wrongPrinterHeld := map[string]string{
			"printer.id":    "printer-1",
			"filament.type": "PLA",
			"user.tags":     "&=nozzle|buddy-hold",
		}
		wrongPrinter := map[string]string{
			"printer.id":    "printer-1",
			"filament.type": "PETG",
			"user.tags":     "&=nozzle",
		}
		held := map[string]string{
			"printer.id":    "printer-3",
			"filament.type": "ABS",
			"user.tags":     "&=nozzle|buddy-hold",
		}
		matched := map[string]string{
			"printer.id":    "printer-4",
			"filament.type": "PLA",
			"user.tags":     "&=nozzle",
		}
		jobs := []printago.PrintJob{
			tagJob("wrong-held", at(1), nil, wrongPrinterHeld),
			tagJob("wrong", at(2), nil, wrongPrinter),
			tagJob("held", at(3), nil, held),
			tagJob("matched", at(4), nil, matched),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"wrong-held": {Status: smartqueue.StatusAssigned, PrinterID: "printer-9"},
			"wrong":      {Status: smartqueue.StatusAssigned, PrinterID: "printer-2"},
			"held":       {Status: smartqueue.StatusAssigned, PrinterID: "printer-3"},
			"matched":    {Status: smartqueue.StatusAssigned, PrinterID: "printer-4"},
		}}

		adds, removes, pins, skipped := diffJobs(t, true, plan, jobs)

		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, []smartqueue.PinWrite{
			{ID: "wrong-held", Tags: mustPin(t, wrongPrinterHeld, "printer-9")},
			{ID: "wrong", Tags: mustPin(t, wrongPrinter, "printer-2")},
			{ID: "held", Tags: mustPin(t, held, "printer-3")},
		})
		assertSkipped(t, skipped)
	})

	t.Run("onUnassignedPrinterIDIsParkPin", func(t *testing.T) {
		pinned := map[string]string{
			"printer.id":    "printer-1",
			"filament.type": "PLA",
			"user.tags":     "&=nozzle",
		}
		pinnedHeld := map[string]string{
			"printer.id":    "printer-2",
			"filament.type": "PETG",
			"user.tags":     "&=nozzle|buddy-hold",
		}
		jobs := []printago.PrintJob{
			tagJob("pinned", at(2), nil, pinned),
			tagJob("pinned-held", at(1), nil, pinnedHeld),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"pinned":      {Status: smartqueue.StatusWaiting},
			"pinned-held": {Status: smartqueue.StatusIncompatible},
		}}

		adds, removes, pins, skipped := diffJobs(t, true, plan, jobs)

		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, []smartqueue.PinWrite{
			{ID: "pinned-held", Tags: mustPark(t, pinnedHeld)},
			{ID: "pinned", Tags: mustPark(t, pinned)},
		})
		assertSkipped(t, skipped)
	})

	t.Run("onOtherStatusesPark", func(t *testing.T) {
		open := map[string]string{"filament.type": "PLA"}
		jobs := []printago.PrintJob{
			tagJob("missing", at(1), nil, open),
			tagJob("waiting", at(2), nil, maps.Clone(open)),
			tagJob("incompatible", at(3), nil, maps.Clone(open)),
			tagJob("merged-row", at(4), nil, maps.Clone(open)),
			tagJob("unreadable-row", at(5), nil, maps.Clone(open)),
			tagJob("blank-printer", at(6), nil, maps.Clone(open)),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"waiting":        {Status: smartqueue.StatusWaiting},
			"incompatible":   {Status: smartqueue.StatusIncompatible},
			"merged-row":     {Status: smartqueue.StatusMerged},
			"unreadable-row": {Status: smartqueue.StatusUnreadable},
			"blank-printer":  {Status: smartqueue.StatusAssigned, PrinterID: ""},
		}}

		adds, removes, pins, skipped := diffJobs(t, true, plan, jobs)

		assertBatches(t, "adds", adds, [][]string{{
			"missing", "waiting", "incompatible", "merged-row", "unreadable-row", "blank-printer",
		}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})

	t.Run("onOmitsChildAndUnreadable", func(t *testing.T) {
		open := map[string]string{"filament.type": "PLA"}
		bad := map[string]string{"user.tags": "keep-me", "printer.id": "printer-1"}
		jobs := []printago.PrintJob{
			tagJob("child", at(1), strPtr("parent"), bad),
			tagJob("bad-time", "not-a-time", nil, bad),
			tagJob("bad-time-tags", "nope", nil, map[string]string{"user.tags": "plain"}),
			tagJob("kept", at(2), nil, open),
		}

		adds, removes, pins, skipped := diffJobs(t, true, smartqueue.Plan{}, jobs)

		assertBatches(t, "adds", adds, [][]string{{"kept"}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})

	t.Run("offClearsUnreadableAndOmitsChild", func(t *testing.T) {
		held := map[string]string{"user.tags": "&=buddy-hold", "filament.type": "PLA"}
		pinned := map[string]string{"printer.id": "printer-1", "filament.type": "PETG"}
		bad := map[string]string{"user.tags": "keep-me", "printer.id": "printer-9"}
		jobs := []printago.PrintJob{
			tagJob("child", "not-a-time", strPtr("parent"), bad),
			tagJob("bad-held", "not-a-time", nil, held),
			tagJob("bad-pinned", "still-nope", nil, pinned),
			tagJob("bad-tags", "???", nil, map[string]string{"user.tags": "plain"}),
		}

		adds, removes, pins, skipped := diffJobs(t, false, smartqueue.Plan{}, jobs)

		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, [][]string{{"bad-held"}})
		assertPins(t, pins, []smartqueue.PinWrite{
			{ID: "bad-pinned", Tags: mustClear(t, pinned)},
		})
		assertSkipped(t, skipped, "bad-tags")
	})

	t.Run("badUserTagsSkipped", func(t *testing.T) {
		open := map[string]string{"filament.type": "PLA"}
		jobs := []printago.PrintJob{
			tagJob("older", at(1), nil, map[string]string{"user.tags": "keep-me"}),
			tagJob("newer", at(2), nil, map[string]string{"user.tags": "|=or", "printer.id": "printer-1"}),
			tagJob("child", at(3), strPtr("parent"), map[string]string{"user.tags": "plain"}),
			tagJob("kept", at(4), nil, open),
		}

		adds, removes, pins, skipped := diffJobs(t, true, smartqueue.Plan{}, jobs)

		assertBatches(t, "adds", adds, [][]string{{"kept"}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped, "older", "newer")

		adds, removes, pins, skipped = diffJobs(t, false, smartqueue.Plan{}, jobs)
		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped, "older", "newer")
	})

	t.Run("matchIsOmitted", func(t *testing.T) {
		parked := map[string]string{"user.tags": "&=buddy-hold", "filament.type": "PLA"}
		pinned := map[string]string{"printer.id": "printer-1", "user.tags": "&=nozzle"}
		clear := map[string]string{"filament.type": "PETG", "user.tags": "&=nozzle"}
		needs := map[string]string{"filament.type": "ABS"}
		jobs := []printago.PrintJob{
			tagJob("parked", at(1), nil, parked),
			tagJob("pinned", at(2), nil, pinned),
			tagJob("clear", at(3), nil, clear),
			tagJob("needs", at(4), nil, needs),
		}
		plan := smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"parked": {Status: smartqueue.StatusWaiting},
			"pinned": {Status: smartqueue.StatusAssigned, PrinterID: "printer-1"},
			"clear":  {Status: smartqueue.StatusWaiting},
			"needs":  {Status: smartqueue.StatusWaiting},
		}}

		adds, removes, pins, skipped := diffJobs(t, true, plan, jobs)
		assertBatches(t, "adds", adds, [][]string{{"clear", "needs"}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)

		offJobs := []printago.PrintJob{
			tagJob("clear", at(1), nil, clear),
			tagJob("held", at(2), nil, map[string]string{"user.tags": "&=buddy-hold"}),
		}
		adds, removes, pins, skipped = diffJobs(t, false, smartqueue.Plan{}, offJobs)
		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, [][]string{{"held"}})
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})

	t.Run("ordersOldestFirst", func(t *testing.T) {
		addsIn := []printago.PrintJob{
			tagJob("add-new", at(3), nil, map[string]string{"filament.type": "PLA"}),
			tagJob("add-old", at(1), nil, map[string]string{"filament.type": "PLA"}),
			tagJob("add-mid", at(2), nil, map[string]string{"filament.type": "PLA"}),
		}
		same := at(5)
		removesIn := []printago.PrintJob{
			tagJob("rem-new", at(4), nil, map[string]string{"user.tags": "&=buddy-hold"}),
			tagJob("pin-old", at(0), nil, map[string]string{"printer.id": "printer-1"}),
			tagJob("rem-old", at(1), nil, map[string]string{"user.tags": "&=a|buddy-hold"}),
			tagJob("pin-new", at(6), nil, map[string]string{"printer.id": "printer-2", "user.tags": "&=buddy-hold"}),
			tagJob("rem-mid", at(2), nil, map[string]string{"user.tags": "&=buddy-hold"}),
			tagJob("stable-a", same, nil, map[string]string{"user.tags": "&=buddy-hold"}),
			tagJob("stable-b", same, nil, map[string]string{"user.tags": "&=buddy-hold"}),
		}

		adds, removes, pins, skipped := diffJobs(t, true, smartqueue.Plan{}, addsIn)
		assertBatches(t, "adds", adds, [][]string{{"add-old", "add-mid", "add-new"}})
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)

		adds, removes, pins, skipped = diffJobs(t, false, smartqueue.Plan{}, removesIn)
		assertBatches(t, "adds", adds, nil)
		assertBatches(t, "removes", removes, [][]string{{"rem-old", "rem-mid", "rem-new", "stable-a", "stable-b"}})
		assertPins(t, pins, []smartqueue.PinWrite{
			{ID: "pin-old", Tags: mustClear(t, removesIn[1].RequiredPrinterTags)},
			{ID: "pin-new", Tags: mustClear(t, removesIn[3].RequiredPrinterTags)},
		})
		assertSkipped(t, skipped)
	})

	t.Run("splitsBatchesAt500", func(t *testing.T) {
		const n = 501
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		addJobs := make([]printago.PrintJob, n)
		removeJobs := make([]printago.PrintJob, n)
		addIDs := make([]string, n)
		removeIDs := make([]string, n)
		for i := 0; i < n; i++ {
			created := base.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
			addIDs[i] = fmt.Sprintf("add-%04d", i)
			removeIDs[i] = fmt.Sprintf("rem-%04d", i)
			addJobs[i] = tagJob(addIDs[i], created, nil, map[string]string{"filament.type": "PLA"})
			removeJobs[i] = tagJob(removeIDs[i], created, nil, map[string]string{"user.tags": "&=buddy-hold"})
		}
		reversedAdds := reverseJobs(addJobs)
		reversedRemoves := reverseJobs(removeJobs)

		adds, removes, pins, skipped := diffJobs(t, true, smartqueue.Plan{}, reversedAdds)
		assertIDOrder(t, adds, addIDs)
		assertBatches(t, "removes", removes, nil)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)

		adds, removes, pins, skipped = diffJobs(t, false, smartqueue.Plan{}, reversedRemoves)
		assertBatches(t, "adds", adds, nil)
		assertIDOrder(t, removes, removeIDs)
		assertPins(t, pins, nil)
		assertSkipped(t, skipped)
	})
}

func at(second int) string {
	return time.Date(2026, 1, 1, 0, 0, second, 0, time.UTC).Format(time.RFC3339)
}

func strPtr(s string) *string { return &s }

func tagJob(id, createdAt string, parent *string, tags map[string]string) printago.PrintJob {
	return printago.PrintJob{
		ID:                  id,
		ParentJobID:         parent,
		CreatedAt:           createdAt,
		RequiredPrinterTags: tags,
	}
}

func diffJobs(t *testing.T, enabled bool, plan smartqueue.Plan, jobs []printago.PrintJob) ([][]string, [][]string, []smartqueue.PinWrite, []smartqueue.SkippedJob) {
	t.Helper()
	before := cloneTagJobs(jobs)
	adds, removes, pins, skipped := smartqueue.TagDiff(enabled, plan, jobs)
	if !sameTagJobs(jobs, before) {
		t.Fatalf("TagDiff mutated jobs")
	}
	return adds, removes, pins, skipped
}

func cloneTagJobs(jobs []printago.PrintJob) []printago.PrintJob {
	out := make([]printago.PrintJob, len(jobs))
	for i, job := range jobs {
		out[i] = job
		out[i].RequiredPrinterTags = maps.Clone(job.RequiredPrinterTags)
		if job.ParentJobID != nil {
			parent := *job.ParentJobID
			out[i].ParentJobID = &parent
		}
	}
	return out
}

func sameTagJobs(got, want []printago.PrintJob) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].CreatedAt != want[i].CreatedAt {
			return false
		}
		if !maps.Equal(got[i].RequiredPrinterTags, want[i].RequiredPrinterTags) {
			return false
		}
		switch {
		case got[i].ParentJobID == nil && want[i].ParentJobID == nil:
		case got[i].ParentJobID == nil || want[i].ParentJobID == nil || *got[i].ParentJobID != *want[i].ParentJobID:
			return false
		}
	}
	return true
}

func assertBatches(t *testing.T, name string, got, want [][]string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %#v, want %#v", name, got, want)
	}
}

func assertPins(t *testing.T, got, want []smartqueue.PinWrite) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("pins = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i].ID != want[i].ID || !maps.Equal(got[i].Tags, want[i].Tags) {
			t.Fatalf("pin %d = {id:%s tags:%#v}, want {id:%s tags:%#v}", i, got[i].ID, got[i].Tags, want[i].ID, want[i].Tags)
		}
	}
}

func assertSkipped(t *testing.T, got []smartqueue.SkippedJob, ids ...string) {
	t.Helper()
	if len(got) != len(ids) {
		t.Fatalf("skipped = %#v, want ids %v", got, ids)
	}
	for i, id := range ids {
		if got[i].ID != id || !errors.Is(got[i].Err, smartqueue.ErrUserTags) {
			t.Fatalf("skipped %d = {id:%s err:%v}, want {id:%s ErrUserTags}", i, got[i].ID, got[i].Err, id)
		}
	}
}

func assertIDOrder(t *testing.T, got [][]string, want []string) {
	t.Helper()
	var flat []string
	for i, batch := range got {
		if len(batch) > 500 {
			t.Fatalf("batch %d has %d ids", i, len(batch))
		}
		if i < len(got)-1 && len(batch) != 500 {
			t.Fatalf("batch %d has %d ids, want 500", i, len(batch))
		}
		flat = append(flat, batch...)
	}
	if len(flat) != len(want) {
		t.Fatalf("ids = %d, want %d", len(flat), len(want))
	}
	for i := range want {
		if flat[i] != want[i] {
			t.Fatalf("ids[%d] = %s, want %s", i, flat[i], want[i])
		}
	}
}

func mustClear(t *testing.T, tags map[string]string) map[string]string {
	t.Helper()
	got, err := smartqueue.ClearTags(tags)
	if err != nil {
		t.Fatalf("ClearTags() error = %v", err)
	}
	return got
}

func mustPin(t *testing.T, tags map[string]string, printerID string) map[string]string {
	t.Helper()
	got, err := smartqueue.Pin(tags, printerID)
	if err != nil {
		t.Fatalf("Pin() error = %v", err)
	}
	return got
}

func mustPark(t *testing.T, tags map[string]string) map[string]string {
	t.Helper()
	got, err := smartqueue.Park(tags)
	if err != nil {
		t.Fatalf("Park() error = %v", err)
	}
	return got
}

func reverseJobs(jobs []printago.PrintJob) []printago.PrintJob {
	out := make([]printago.PrintJob, len(jobs))
	for i := range jobs {
		out[i] = jobs[len(jobs)-1-i]
	}
	return out
}
