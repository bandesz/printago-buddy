package web

import (
	"context"
	"errors"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestQueuePageNextPrinter(t *testing.T) {
	jobID := "job-run"
	printerID := "p1"
	minutes := 8.0

	t.Run("idle printer", func(t *testing.T) {
		api := &recordingClient{printers: []printago.Printer{{ID: "p1", Name: "Alpha", IsOnline: true}}}
		srv, _ := newQueuePage(t, api)
		page := renderQueue(t, srv)
		assertNextPrinter(t, page, "next printer available in\n0 minutes")
		if strings.Contains(outerElementByID(t, page, "queue-live"), `id="next-printer"`) {
			t.Fatalf("badge is inside #queue-live:\n%s", page)
		}
	})

	t.Run("soonest remaining time", func(t *testing.T) {
		api := &recordingClient{
			printers: []printago.Printer{
				{ID: "off", Name: "Down", IsOnline: false},
				{ID: "p1", Name: "Runner", IsOnline: true, PrintingJobID: &jobID},
			},
			activeJobs: []printago.PrintJob{{
				ID: jobID, Status: "printing", AssignedPrinterID: &printerID,
			}},
		}
		srv, _ := newQueuePage(t, api)
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: &minutes, State: "RUNNING"},
			}
		})
		assertNextPrinter(t, renderQueue(t, srv), "next printer available in\n8 minutes")
	})

	t.Run("turned off only", func(t *testing.T) {
		api := &recordingClient{printers: []printago.Printer{{ID: "off", Name: "Down", IsOnline: false}}}
		srv, _ := newQueuePage(t, api)
		assertNextPrinter(t, renderQueue(t, srv), "")
	})
}

func TestQueuePageGoesLive(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{sharedCopy("copy-old", time.Hour)}}
	srv, sched := newQueuePage(t, api)
	if sched.Snapshot() != nil {
		t.Fatalf("Snapshot() = %+v, want nil", sched.Snapshot())
	}

	html := renderQueue(t, srv)
	if !strings.Contains(html, ">Print Queue<") {
		t.Fatalf("heading missing:\n%s", html)
	}
	assertConnecting(t, html)
	if !strings.Contains(html, `id="job-copy-old"`) {
		t.Fatalf("#job-copy-old missing:\n%s", html)
	}
	live := outerElementByID(t, html, "queue-live")
	if strings.Count(html, `id="smart-queue-toggle"`) != 1 || !strings.Contains(live, `id="smart-queue-toggle"`) {
		t.Fatalf("#smart-queue-toggle count = %d, want the one inside #queue-live:\n%s", strings.Count(html, `id="smart-queue-toggle"`), html)
	}
	if strings.Contains(live, `id="half-life-input"`) || strings.Contains(live, `id="live-status"`) {
		t.Fatalf("#half-life-input or #live-status is inside #queue-live:\n%s", live)
	}
	if !strings.Contains(html, `id="half-life-input"`) {
		t.Fatalf("#half-life-input missing:\n%s", html)
	}
	if strings.Contains(html, `id="last-refresh"`) || strings.Contains(html, "location.reload") {
		t.Fatalf("reload chrome still present:\n%s", html)
	}
	form := elementByID(t, html, "smart-queue-toggle")
	if !strings.Contains(form, "confirm('"+confirmTurnOn+"')") {
		t.Fatalf("smart queue confirm = %s, want the turn-on question", form)
	}
	if !strings.Contains(html, "confirm('Cancel this job?')") {
		t.Fatalf("cancel confirm missing:\n%s", html)
	}
	view := srv.BuildQueueView(context.Background(), nil)
	if live != view.SnapshotHTML {
		t.Fatalf("#queue-live =\n%s\nwant BuildQueueView HTML\n%s", live, view.SnapshotHTML)
	}

	t.Run("query error", func(t *testing.T) {
		page := newBannerServer(t, api, &smartqueue.Plan{})
		const query = "disk full"
		html := renderQueueURL(t, page, "/queue?error="+url.QueryEscape(query))
		view := page.BuildQueueView(context.Background(), nil)
		if strings.Contains(view.SnapshotHTML, query) {
			t.Fatalf("BuildQueueView includes the query:\n%s", view.SnapshotHTML)
		}
		assertQueueLivePlusQuery(t, html, view.SnapshotHTML, query)
		assertBannerTexts(t, html, query)
	})

	t.Run("query and plan error", func(t *testing.T) {
		page := newBannerServer(t, api, &smartqueue.Plan{Err: "poll failed"})
		html := renderQueueURL(t, page, "/queue?error="+url.QueryEscape("disk full"))
		view := page.BuildQueueView(context.Background(), nil)
		if strings.Contains(view.SnapshotHTML, "disk full") {
			t.Fatalf("BuildQueueView includes the query:\n%s", view.SnapshotHTML)
		}
		assertQueueLivePlusQuery(t, html, view.SnapshotHTML, "disk full")
		assertBannerTexts(t, html, "disk full", "poll failed")
	})

	t.Run("escaped query", func(t *testing.T) {
		page := newBannerServer(t, api, &smartqueue.Plan{})
		const query = `a<b&c`
		html := renderQueueURL(t, page, "/queue?error="+url.QueryEscape(query))
		view := page.BuildQueueView(context.Background(), nil)
		assertQueueLivePlusQuery(t, html, view.SnapshotHTML, query)
		banner := errorBanner(t, html)
		if strings.Contains(banner, query) || banner != "a&lt;b&amp;c" {
			t.Fatalf("banner = %q, want escaped query", banner)
		}
	})

	t.Run("smart queue on", func(t *testing.T) {
		page := newBannerServer(t, api, &smartqueue.Plan{Enabled: true})
		html := renderQueue(t, page)
		form := elementByID(t, html, "smart-queue-toggle")
		if !strings.Contains(form, "confirm('"+confirmTurnOff+"')") {
			t.Fatalf("smart queue confirm = %s, want the turn-off question", form)
		}
		live := outerElementByID(t, html, "queue-live")
		if !strings.Contains(live, `id="smart-queue-toggle"`) || strings.Contains(live, `id="half-life-input"`) {
			t.Fatalf("toggle or half-life is in the wrong place:\n%s", html)
		}
	})
}

func TestQueuePageJobLoadError(t *testing.T) {
	api := &viewClient{jobsErr: errors.New("disk full")}
	srv := newViewServer(t, api, nil)
	html := renderQueue(t, srv)
	assertConnecting(t, html)
	assertBannerTexts(t, html, "Failed to load print jobs: disk full")
	if strings.Contains(html, `id="job-`) || strings.Contains(html, "<table>") {
		t.Fatalf("load error rendered a job table:\n%s", html)
	}
	assertDataStatus(t, html, "")
}

func TestQueuePageDataStatusFresh(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{{ID: "job-1", PartName: "Widget"}}}
	srv := newViewServer(t, api, nil)
	srv.SetDataStatus(func() string { return "" })
	html := renderQueue(t, srv)
	assertConnecting(t, html)
	assertDataStatus(t, html, "")
	if !strings.Contains(html, `id="job-job-1"`) {
		t.Fatalf("table missing:\n%s", html)
	}

	t.Run("nil function", func(t *testing.T) {
		page := newViewServer(t, api, nil)
		page.SetDataStatus(nil)
		got := renderQueue(t, page)
		assertConnecting(t, got)
		assertDataStatus(t, got, "")
	})
}

func TestQueuePageDataStatusEmptyQueue(t *testing.T) {
	srv := newViewServer(t, &viewClient{}, nil)
	srv.SetDataStatus(func() string { return "" })
	html := renderQueue(t, srv)
	if !strings.Contains(html, "No pending print jobs.") {
		t.Fatalf("empty queue text missing:\n%s", html)
	}
	assertConnecting(t, html)
	assertDataStatus(t, html, "")
}

func TestQueuePageDataStatusStale(t *testing.T) {
	t.Run("active clock", func(t *testing.T) {
		api := &viewClient{}
		cs := newCountedStore(t, api)
		srv := newViewServer(t, api, nil)
		srv.SetDataStatus(cs.store.DataStatusText)

		fresh := renderQueue(t, srv)
		assertDataStatus(t, fresh, "")

		cs.ageActiveClock(t)
		html := renderQueue(t, srv)
		if !strings.Contains(html, "No pending print jobs.") {
			t.Fatalf("empty queue text missing:\n%s", html)
		}
		assertConnecting(t, html)
		assertDataStatus(t, html, "")
	})

	t.Run("broker down", func(t *testing.T) {
		api := &viewClient{jobs: []printago.PrintJob{{ID: "job-1", PartName: "Widget"}}}
		cs := newCountedStore(t, api)
		srv := newViewServer(t, api, nil)
		srv.SetDataStatus(cs.store.DataStatusText)

		cs.brokerDownPastMinute(t)
		html := renderQueue(t, srv)
		if !strings.Contains(html, `id="job-job-1"`) {
			t.Fatalf("last row missing:\n%s", html)
		}
		assertConnecting(t, html)
		assertDataStatus(t, html, "Data is stale")

		emptyAPI := &viewClient{}
		emptyCS := newCountedStore(t, emptyAPI)
		emptySrv := newViewServer(t, emptyAPI, nil)
		emptySrv.SetDataStatus(emptyCS.store.DataStatusText)
		emptyCS.brokerDownPastMinute(t)
		empty := renderQueue(t, emptySrv)
		if !strings.Contains(empty, "No pending print jobs.") {
			t.Fatalf("empty queue text missing:\n%s", empty)
		}
		assertConnecting(t, empty)
		assertDataStatus(t, empty, "Data is stale")
	})

	t.Run("telemetry age", func(t *testing.T) {
		percent := 42.5
		api := &viewClient{
			activeJobs: []printago.PrintJob{{ID: "job-active", PartName: "plate", Status: "printing"}},
			telemetry: map[string]printago.PrintTelemetry{
				"job-active": {
					Percent: &percent,
					Event: &printago.TelemetryEvent{
						Severity: "info", Message: "old", At: "2020-01-01T00:00:00Z",
					},
				},
			},
		}
		cs := newCountedStore(t, api)
		cs.now = cs.now.Add(2 * time.Minute)
		cs.refreshCounted(t)
		cs.store.RefreshActivePrintJobs(context.Background())
		cs.assertCountedFresh(t)

		sample, err := cs.store.GetPrintJobTelemetry(context.Background(), "job-active")
		if err != nil {
			t.Fatalf("GetPrintJobTelemetry: %v", err)
		}
		if sample != (printago.PrintTelemetry{}) {
			t.Fatalf("telemetry = %+v, want the cache left empty", sample)
		}
		if got := cs.store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty when the client holds an old telemetry sample", got)
		}

		srv := newViewServer(t, api, nil)
		srv.SetDataStatus(cs.store.DataStatusText)
		html := renderQueue(t, srv)
		assertConnecting(t, html)
		assertDataStatus(t, html, "")
	})
}

func TestQueuePageDoesNotMatchOnReload(t *testing.T) {
	api := queueFixture()
	srv, sched := newQueuePage(t, api)
	if err := sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	snap := sched.Snapshot()
	if snap == nil {
		t.Fatal("Snapshot() = nil, want a published plan")
	}
	if snap.Enabled {
		t.Fatal("Enabled = true, want false")
	}
	assertSnapRow(t, snap, "copy-old", smartqueue.StatusAssigned, "Alpha")
	assertSnapRow(t, snap, "copy-young", smartqueue.StatusWaiting, "")
	assertSnapRow(t, snap, "nameless", smartqueue.StatusAssigned, "printer-blank")
	assertSnapRow(t, snap, "incompatible", smartqueue.StatusIncompatible, "")
	assertSnapRow(t, snap, "child", smartqueue.StatusMerged, "")
	assertSnapRow(t, snap, "unreadable", smartqueue.StatusUnreadable, "")

	api.resetCalls()
	html := renderQueue(t, srv)
	assertRenderDidNotMatch(t, api.calls)

	if !strings.Contains(html, "<th>Assignment</th>") {
		t.Fatalf("column header Assignment missing:\n%s", html)
	}
	if !strings.Contains(html, "Best Matching Printers") {
		t.Fatalf("best-matching printers column missing while smart queue is off:\n%s", html)
	}
	if strings.Index(html, "<th>Assignment</th>") > strings.Index(html, "<th>Best Matching Printers</th>") ||
		strings.Index(html, `<td class="assignment">`) > strings.Index(html, `class="printer-list"`) {
		t.Fatalf("Assignment column is not left of Best Matching Printers:\n%s", html)
	}
	if !strings.Contains(html, ">Prioritize<") || !strings.Contains(html, ">Cancel<") {
		t.Fatalf("Prioritize or Cancel missing:\n%s", html)
	}
	if strings.Contains(html, "location.reload") || strings.Contains(html, `id="last-refresh"`) {
		t.Fatalf("queue page still reloads itself:\n%s", html)
	}

	got := assignmentCells(t, html)
	want := []string{
		`<span id="assignment-order-copy-old">1</span> ` + "\u00b7 Alpha",
		`<span id="assignment-order-nameless">2</span> ` + "\u00b7 printer-blank",
		"No compatible printer",
		"Part of a merged plate",
		"Unreadable job age",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("assignment cells = %#v, want %#v\n%s", got, want, html)
	}
	if strings.Count(html, ">Widget<") != 1 || strings.Count(html, ">Plate 1<") != 1 || strings.Count(html, ">Crimson<") != 1 {
		t.Fatalf("copies that share a part, label, and color stayed separate:\n%s", html)
	}
	if !strings.Contains(html, `class="job-count">x2<`) || strings.Contains(html, `class="job-count">x1<`) {
		t.Fatalf("quantity badge missing:\n%s", html)
	}
	if strings.Contains(html, `id="job-copy-young"`) {
		t.Fatalf("younger copy rendered its own row:\n%s", html)
	}
}

func TestQueuePageNilSnapshotShowsCalculating(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{
		sharedCopy("copy-old", 2*time.Hour),
		sharedCopy("copy-young", time.Hour),
	}}
	srv, sched := newQueuePage(t, api)
	if sched.Snapshot() != nil {
		t.Fatalf("Snapshot() = %+v, want nil", sched.Snapshot())
	}

	html := renderQueue(t, srv)
	assertRenderDidNotMatch(t, api.calls)
	got := assignmentCells(t, html)
	want := []string{"Calculating…"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("assignment cells = %#v, want %#v\n%s", got, want, html)
	}
	if !strings.Contains(html, `class="job-count">x2<`) {
		t.Fatalf("quantity badge missing:\n%s", html)
	}
	if strings.Contains(got[0], "...") {
		t.Fatal("calculating text uses three dots, want …")
	}
}

func TestQueueAssignmentOrder(t *testing.T) {
	copyLate := sharedCopy("copy-late", time.Hour)
	copyEarly := sharedCopy("copy-early", 2*time.Hour)
	twinLate := distinctCopy("twin-late", time.Hour, "Plate 9")
	twinEarly := distinctCopy("twin-early", 2*time.Hour, "Plate 9")
	parent := "parent-plate"
	now := time.Now().UTC().Format(time.RFC3339)
	api := &recordingClient{jobs: []printago.PrintJob{
		{ID: "job-alpha", PartName: "Named", Priority: 100, CreatedAt: now},
		{ID: "job-blank", PartName: "Blank", Priority: 100, CreatedAt: now},
		copyLate,
		copyEarly,
		twinLate,
		twinEarly,
		{ID: "job-wait", PartName: "Wait", Priority: 100, CreatedAt: now},
		{ID: "job-none", PartName: "None", Priority: 100, CreatedAt: now},
		{ID: "job-child", PartName: "Child", Priority: 100, ParentJobID: &parent, CreatedAt: now},
		{ID: "job-clock", PartName: "Clock", Priority: 100, CreatedAt: "not-a-time"},
	}}
	rows := map[string]smartqueue.Row{
		"job-alpha":  {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1},
		"job-blank":  {PrinterID: "printer-blank", Status: smartqueue.StatusAssigned, Order: 1},
		"copy-late":  {PrinterID: "p-beta", PrinterName: "Beta", Status: smartqueue.StatusAssigned, Order: 2},
		"copy-early": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1},
		"twin-late":  {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 2},
		"twin-early": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1},
		"job-wait":   {Status: smartqueue.StatusWaiting},
		"job-none":   {Status: smartqueue.StatusIncompatible},
		"job-child":  {Status: smartqueue.StatusMerged},
		"job-clock":  {Status: smartqueue.StatusUnreadable},
	}

	off := renderQueue(t, newBannerServer(t, api, &smartqueue.Plan{Rows: rows}))
	assertAssignmentText(t, off, "job-alpha", "1 \u00b7 Alpha")
	if got := spanText(t, off, "assignment-order-job-alpha"); got != "1" {
		t.Fatalf("#assignment-order-job-alpha = %q, want 1", got)
	}
	assertAssignmentText(t, off, "job-blank", "1 \u00b7 printer-blank")
	if got := spanText(t, off, "assignment-order-job-blank"); got != "1" {
		t.Fatalf("#assignment-order-job-blank = %q, want 1", got)
	}

	group := assignmentCell(t, off, "copy-late")
	earlyAt := strings.Index(group, `id="assignment-order-copy-early"`)
	lateAt := strings.Index(group, `id="assignment-order-copy-late"`)
	if earlyAt < 0 || lateAt < earlyAt {
		t.Fatalf("grouped assignment = %s, want order 1 then order 2", group)
	}
	if spanText(t, group, "assignment-order-copy-early") != "1" || spanText(t, group, "assignment-order-copy-late") != "2" {
		t.Fatalf("grouped spans = %s, want 1 then 2", group)
	}
	text := visibleText(group)
	alphaAt := strings.Index(text, "1 \u00b7 Alpha")
	betaAt := strings.Index(text, "2 \u00b7 Beta")
	if alphaAt < 0 || betaAt < alphaAt {
		t.Fatalf("grouped text = %q, want 1 · Alpha before 2 · Beta", text)
	}
	twins := assignmentCell(t, off, "twin-late")
	firstTwin := strings.Index(twins, `id="assignment-order-twin-early"`)
	secondTwin := strings.Index(twins, `id="assignment-order-twin-late"`)
	if firstTwin < 0 || secondTwin < firstTwin {
		t.Fatalf("same-printer lines = %s, want both copies with order 1 first", twins)
	}
	twinText := visibleText(twins)
	if strings.Count(twinText, "\u00b7 Alpha") != 2 || strings.Index(twinText, "1 \u00b7 Alpha") > strings.Index(twinText, "2 \u00b7 Alpha") {
		t.Fatalf("same-printer text = %q, want 1 · Alpha then 2 · Alpha", twinText)
	}

	for _, tc := range []struct{ id, want string }{
		{"job-wait", "Waiting for a printer"},
		{"job-none", "No compatible printer"},
		{"job-child", "Part of a merged plate"},
		{"job-clock", "Unreadable job age"},
	} {
		cell := assignmentCell(t, off, tc.id)
		if visibleText(cell) != tc.want || strings.Contains(cell, `id="assignment-order-`) {
			t.Fatalf("%s cell = %s, want %q with no setup number", tc.id, cell, tc.want)
		}
	}

	if !strings.Contains(off, "Best Matching Printers") {
		t.Fatalf("best-matching printers column missing while the plan is off:\n%s", off)
	}
	on := renderQueue(t, newBannerServer(t, api, &smartqueue.Plan{Enabled: true, Rows: rows}))
	if strings.Contains(on, "Best Matching Printers") || strings.Contains(on, `class="printer-list"`) {
		t.Fatalf("best-matching printers column present while smart queue is on:\n%s", on)
	}
	assertAssignmentText(t, on, "job-alpha", "1 \u00b7 Alpha")
}

func TestQueuePlanErrorKeepsAssignment(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{sharedCopy("job-kept", time.Hour)}}
	plan := &smartqueue.Plan{
		Err: "reservations failed",
		Rows: map[string]smartqueue.Row{
			"job-kept": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned, Order: 1},
		},
	}
	html := renderQueue(t, newBannerServer(t, api, plan))
	assertAssignmentText(t, html, "job-kept", "1 \u00b7 Alpha")
	if got := spanText(t, html, "assignment-order-job-kept"); got != "1" {
		t.Fatalf("#assignment-order-job-kept = %q, want 1", got)
	}
	assertBannerTexts(t, html, plan.Err)

	blank := renderQueue(t, newBannerServer(t, api, nil))
	assertAssignmentText(t, blank, "job-kept", "Calculating…")
	if strings.Contains(blank, `id="assignment-order-`) {
		t.Fatalf("nil plan rendered a setup number:\n%s", blank)
	}
}

func assignmentCell(t *testing.T, page, jobID string) string {
	t.Helper()
	marker := `id="job-` + jobID + `"`
	i := strings.Index(page, marker)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", marker, page)
	}
	start := strings.LastIndex(page[:i], "<tr")
	if start < 0 {
		t.Fatalf("%s is not in a row:\n%s", marker, page)
	}
	end := strings.Index(page[start:], "</tr>")
	if end < 0 {
		t.Fatalf("%s row is not closed:\n%s", marker, page)
	}
	cells := assignmentCells(t, page[start:start+end])
	if len(cells) != 1 {
		t.Fatalf("job %s assignment cells = %#v", jobID, cells)
	}
	return cells[0]
}

func spanText(t *testing.T, html, id string) string {
	t.Helper()
	open := `<span id="` + id + `">`
	i := strings.Index(html, open)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", id, html)
	}
	rest := html[i+len(open):]
	end := strings.Index(rest, "</span>")
	if end < 0 {
		t.Fatalf("%s is not closed:\n%s", id, html)
	}
	return rest[:end]
}

func visibleText(html string) string {
	var b strings.Builder
	for {
		start := strings.Index(html, "<")
		if start < 0 {
			b.WriteString(html)
			break
		}
		b.WriteString(html[:start])
		end := strings.Index(html[start:], ">")
		if end < 0 {
			b.WriteString(html[start:])
			break
		}
		html = html[start+end+1:]
	}
	return strings.TrimSpace(b.String())
}

func assertAssignmentText(t *testing.T, page, jobID, want string) {
	t.Helper()
	if got := visibleText(assignmentCell(t, page, jobID)); got != want {
		t.Fatalf("job %s assignment = %q, want %q", jobID, got, want)
	}
}

func TestEmptyQueuePage(t *testing.T) {
	api := &recordingClient{printers: []printago.Printer{{ID: "p-alpha", Name: "Alpha"}}}
	srv, sched := newQueuePage(t, api)
	if err := sched.Poll(context.Background()); err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	snap := sched.Snapshot()
	if snap == nil || len(snap.Rows) != 0 || snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want an empty disabled plan", snap)
	}

	api.resetCalls()
	html := renderQueue(t, srv)
	assertRenderDidNotMatch(t, api.calls)
	if !strings.Contains(html, "No pending print jobs.") {
		t.Fatalf("empty queue text missing:\n%s", html)
	}
	if strings.Contains(html, "Calculating") || strings.Contains(html, "<th>Assignment</th>") {
		t.Fatalf("empty queue rendered an assignment column:\n%s", html)
	}
}

func TestQueueBanner(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{sharedCopy("copy-old", time.Hour)}}

	t.Run("plan error", func(t *testing.T) {
		srv := newBannerServer(t, api, &smartqueue.Plan{Err: "poll failed"})
		html := renderQueue(t, srv)
		assertBannerTexts(t, html, "poll failed")
	})

	t.Run("query error", func(t *testing.T) {
		srv := newBannerServer(t, api, &smartqueue.Plan{})
		html := renderQueueURL(t, srv, "/queue?error="+url.QueryEscape("disk full"))
		assertBannerTexts(t, html, "disk full")
	})

	t.Run("both differ", func(t *testing.T) {
		srv := newBannerServer(t, api, &smartqueue.Plan{Err: "poll failed"})
		html := renderQueueURL(t, srv, "/queue?error="+url.QueryEscape("disk full"))
		assertBannerTexts(t, html, "disk full", "poll failed")
	})

	t.Run("both equal", func(t *testing.T) {
		srv := newBannerServer(t, api, &smartqueue.Plan{Err: "disk full"})
		html := renderQueueURL(t, srv, "/queue?error="+url.QueryEscape("disk full"))
		assertBannerTexts(t, html, "disk full")
	})

	t.Run("nil snapshot query", func(t *testing.T) {
		srv := newBannerServer(t, api, nil)
		html := renderQueueURL(t, srv, "/queue?error="+url.QueryEscape("disk full"))
		assertBannerTexts(t, html, "disk full")
	})
}

const (
	confirmTurnOn  = "Turn on smart queue? Printago stops automatic matching now. Buddy assigns jobs in the background, and a printer starts only after those assignments are saved."
	confirmTurnOff = "Turn off smart queue? Printago automatic matching turns back on now. Printer assignments and park tags clear in the background."
)

func TestSmartQueueToggle(t *testing.T) {
	t.Run("nil snapshot", func(t *testing.T) {
		api := queueFixture()
		srv, sched := newQueuePage(t, api)
		if sched.Snapshot() != nil {
			t.Fatalf("Snapshot() = %+v, want nil", sched.Snapshot())
		}
		html := renderQueue(t, srv)
		assertSmartQueueToggle(t, html, "Smart queue: Off", "on", confirmTurnOn)
		if !strings.Contains(html, "Best Matching Printers") || !strings.Contains(html, ">Prioritize<") {
			t.Fatalf("best-matching printers or Prioritize missing while smart queue is off:\n%s", html)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		api := queueFixture()
		srv, sched := newQueuePage(t, api)
		if err := sched.Poll(context.Background()); err != nil {
			t.Fatalf("Poll() error = %v", err)
		}
		snap := sched.Snapshot()
		if snap == nil || snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want disabled", snap)
		}
		html := renderQueue(t, srv)
		assertSmartQueueToggle(t, html, "Smart queue: Off", "on", confirmTurnOn)
		if !strings.Contains(html, "Best Matching Printers") {
			t.Fatalf("best-matching printers column missing while smart queue is off:\n%s", html)
		}
	})

	t.Run("enabled", func(t *testing.T) {
		srv, sched := enabledQueuePage(t, queueFixture())
		if snap := sched.Snapshot(); snap == nil || !snap.Enabled {
			t.Fatalf("Snapshot() = %+v, want enabled", snap)
		}
		html := renderQueue(t, srv)
		assertSmartQueueToggle(t, html, "Smart queue: On", "off", confirmTurnOff)
	})
}

func TestSmartQueuePost(t *testing.T) {
	t.Run("on", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, nil)
		rec := postSmartQueue(t, srv, "on")
		assertSeeOther(t, rec, "/queue")
		if stub.enables != 1 || stub.disables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Enable once", stub.enables, stub.disables)
		}
		assertNoPrintago(t, api)
	})

	t.Run("off", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, nil)
		rec := postSmartQueue(t, srv, "off")
		assertSeeOther(t, rec, "/queue")
		if stub.disables != 1 || stub.enables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Disable once", stub.enables, stub.disables)
		}
		assertNoPrintago(t, api)
	})

	t.Run("invalid", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, nil)
		rec := postSmartQueue(t, srv, "maybe")
		assertSeeOther(t, rec, "/queue?error=invalid%20smart%20queue%20value")
		if stub.enables != 0 || stub.disables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want neither", stub.enables, stub.disables)
		}
		assertNoPrintago(t, api)
	})

	t.Run("enable error", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, errors.New("disk full"))
		rec := postSmartQueue(t, srv, "on")
		assertSeeOther(t, rec, "/queue?error=Smart%20queue%20update%20failed%3A%20disk%20full")
		if stub.enables != 1 || stub.disables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Enable once", stub.enables, stub.disables)
		}
		assertNoPrintago(t, api)
	})

	t.Run("disable error", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, errors.New("tags stuck"))
		rec := postSmartQueue(t, srv, "off")
		assertSeeOther(t, rec, "/queue?error=Smart%20queue%20update%20failed%3A%20tags%20stuck")
		if stub.disables != 1 || stub.enables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Disable once", stub.enables, stub.disables)
		}
		assertNoPrintago(t, api)
	})

	t.Run("nil scheduler", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy("copy-old", time.Hour)}}
		srv, err := NewServer(api, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		html := renderQueue(t, srv)
		got := assignmentCells(t, html)
		if len(got) != 1 || got[0] != "Calculating…" {
			t.Fatalf("assignment cells = %#v, want Calculating…", got)
		}
	})

	t.Run("off while parked", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{parkedJob("held-job")}}
		srv, sched, path := newStatefulQueue(t, api)
		if err := sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		api.resetCalls()

		rec := postSmartQueue(t, srv, "off")
		assertSeeOther(t, rec, "/queue")
		assertSavedEnabled(t, path, false)
		if api.callCount("patch-settings") != 1 {
			t.Fatalf("settings calls = %d, want 1", api.callCount("patch-settings"))
		}
		assertStillHeld(t, api, "held-job")
		html := renderQueue(t, srv)
		assertSmartQueueToggle(t, html, "Smart queue: Off", "on", confirmTurnOn)
	})

	t.Run("invalid leaves the state file unwritten", func(t *testing.T) {
		api := &recordingClient{}
		srv, _, path := newStatefulQueue(t, api)
		rec := postSmartQueue(t, srv, "maybe")
		assertSeeOther(t, rec, "/queue?error=invalid%20smart%20queue%20value")
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("state file stat = %v, want missing", statErr)
		}
		if api.callCount("get-settings") != 0 || api.callCount("patch-settings") != 0 {
			t.Fatalf("calls = %v, want no settings call", api.callsCopy())
		}
	})

	t.Run("settings failure shows the saved choice", func(t *testing.T) {
		t.Run("on", func(t *testing.T) {
			api := &recordingClient{jobs: []printago.PrintJob{parkedJob("held-job")}}
			srv, _, path := newStatefulQueue(t, api)
			api.settingsErr = errors.New("disk full")

			rec := postSmartQueue(t, srv, "on")
			assertSeeOther(t, rec, "/queue?error=Smart%20queue%20update%20failed%3A%20disk%20full")
			assertSavedEnabled(t, path, true)
			assertStillHeld(t, api, "held-job")
			html := renderQueueURL(t, srv, rec.Header().Get("Location"))
			assertBannerTexts(t, html, "Smart queue update failed: disk full")
			assertSmartQueueToggle(t, html, "Smart queue: On", "off", confirmTurnOff)
		})

		t.Run("off", func(t *testing.T) {
			api := &recordingClient{jobs: []printago.PrintJob{parkedJob("held-job")}}
			srv, sched, path := newStatefulQueue(t, api)
			if err := sched.Enable(context.Background()); err != nil {
				t.Fatalf("Enable() error = %v", err)
			}
			api.resetCalls()
			api.settingsErr = errors.New("matching stuck")

			rec := postSmartQueue(t, srv, "off")
			assertSeeOther(t, rec, "/queue?error=Smart%20queue%20update%20failed%3A%20matching%20stuck")
			assertSavedEnabled(t, path, false)
			assertStillHeld(t, api, "held-job")
			html := renderQueueURL(t, srv, rec.Header().Get("Location"))
			assertBannerTexts(t, html, "Smart queue update failed: matching stuck")
			assertSmartQueueToggle(t, html, "Smart queue: Off", "on", confirmTurnOn)
		})
	})
}

func TestPrioritizePost(t *testing.T) {
	const jobID = "abcdef0123456789abcdef01"

	t.Run("valid", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, nil)
		rec := postPrioritize(t, srv, jobID)
		assertSeeOther(t, rec, "/queue")
		if len(stub.prioritized) != 1 || stub.prioritized[0] != jobID {
			t.Fatalf("Prioritize calls = %v, want [%s]", stub.prioritized, jobID)
		}
		assertNoPrintago(t, api)
	})

	t.Run("error", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, errors.New("disk full"))
		rec := postPrioritize(t, srv, jobID)
		assertSeeOther(t, rec, "/queue?error=Failed%20to%20prioritize%20job%3A%20disk%20full")
		if len(stub.prioritized) != 1 || stub.prioritized[0] != jobID {
			t.Fatalf("Prioritize calls = %v, want [%s]", stub.prioritized, jobID)
		}
		assertNoPrintago(t, api)
	})

	t.Run("invalid", func(t *testing.T) {
		api, stub, srv := smartQueuePostFixture(t, nil)
		rec := postPrioritize(t, srv, "nope")
		assertSeeOther(t, rec, "/queue?error=invalid+job+id")
		if len(stub.prioritized) != 0 {
			t.Fatalf("Prioritize calls = %v, want none", stub.prioritized)
		}
		assertNoPrintago(t, api)
	})
}

type stubScheduler struct {
	enables     int
	disables    int
	prioritized []string
	err         error
	plan        *smartqueue.Plan
	halfLife    string
}

func (s *stubScheduler) Snapshot() *smartqueue.Plan { return s.plan }

func (s *stubScheduler) Enable(context.Context) error {
	s.enables++
	return s.err
}

func (s *stubScheduler) Disable(context.Context) error {
	s.disables++
	return s.err
}

func (s *stubScheduler) Prioritize(_ context.Context, jobID string) error {
	s.prioritized = append(s.prioritized, jobID)
	return s.err
}

func (s *stubScheduler) HalfLife() string {
	if s.halfLife == "" {
		return "1h"
	}
	return s.halfLife
}

func (s *stubScheduler) SetHalfLife(_ context.Context, raw string) error {
	s.halfLife = raw
	return s.err
}

func smartQueuePostFixture(t *testing.T, updateErr error) (*recordingClient, *stubScheduler, *Server) {
	t.Helper()
	api := &recordingClient{}
	stub := &stubScheduler{err: updateErr}
	return api, stub, newSwitchServer(t, api, stub)
}

func assertSeeOther(t *testing.T, rec *httptest.ResponseRecorder, loc string) {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body:\n%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != loc {
		t.Fatalf("Location = %q, want %q", got, loc)
	}
}

func assertNoPrintago(t *testing.T, api *recordingClient) {
	t.Helper()
	if calls := api.callsCopy(); len(calls) != 0 {
		t.Fatalf("Printago calls = %v, want none", calls)
	}
}

func newSwitchServer(t *testing.T, api printago.ClientInterface, sched queueScheduler) *Server {
	t.Helper()
	srv, err := NewServer(api, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.scheduler = sched
	return srv
}

func postSmartQueue(t *testing.T, srv *Server, enabled string) *httptest.ResponseRecorder {
	t.Helper()
	return postForm(t, srv, "/smart-queue", url.Values{"enabled": {enabled}})
}

func postPrioritize(t *testing.T, srv *Server, jobID string) *httptest.ResponseRecorder {
	t.Helper()
	return postForm(t, srv, "/prioritize-job", url.Values{"id": {jobID}})
}

func postForm(t *testing.T, srv *Server, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	return rec
}

func TestBestMatching(t *testing.T) {
	api := queueFixture()
	api.jobs = append(api.jobs, printago.PrintJob{
		ID:        "low-job",
		PartName:  "Filler",
		Priority:  1000,
		CreatedAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
	})
	srv, sched := enabledQueuePage(t, api)
	if snap := sched.Snapshot(); snap == nil || !snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want enabled", snap)
	}

	html := renderQueue(t, srv)
	split := strings.Index(html, "Low priority")
	if split < 0 || !strings.Contains(html[:split], ">Widget<") || !strings.Contains(html[split:], ">Filler<") {
		t.Fatalf("normal or low-priority section missing:\n%s", html)
	}
	for _, section := range []string{html[:split], html[split:]} {
		if strings.Contains(section, "Best Matching Printers") || strings.Contains(section, `class="printer-list"`) {
			t.Fatalf("best-matching printers column present while smart queue is on:\n%s", html)
		}
		if !strings.Contains(section, ">Prioritize<") {
			t.Fatalf("Prioritize button missing while smart queue is on:\n%s", html)
		}
	}
}

func enabledQueuePage(t *testing.T, api *recordingClient) (*Server, *smartqueue.Scheduler) {
	t.Helper()
	srv, sched := newQueuePage(t, api)
	if err := sched.Enable(context.Background()); err != nil {
		t.Fatalf("Enable() error = %v", err)
	}
	return srv, sched
}

func assertSmartQueueToggle(t *testing.T, html, label, enabled, confirm string) {
	t.Helper()
	form := elementByID(t, html, "smart-queue-toggle")
	if !strings.Contains(form, `method="POST"`) || !strings.Contains(form, `action="/smart-queue"`) {
		t.Fatalf("smart queue toggle form = %s, want POST /smart-queue", form)
	}
	if !strings.Contains(form, label) {
		t.Fatalf("smart queue toggle = %s, want label %q", form, label)
	}
	other := "Smart queue: On"
	if label == other {
		other = "Smart queue: Off"
	}
	if strings.Contains(form, other) {
		t.Fatalf("smart queue toggle contains %q:\n%s", other, form)
	}
	hidden := `<input type="hidden" name="enabled" value="` + enabled + `">`
	if !strings.Contains(form, hidden) {
		t.Fatalf("hidden enabled input missing %s:\n%s", hidden, form)
	}
	if !strings.Contains(form, "confirm('"+confirm+"')") {
		t.Fatalf("confirm text = %s, want %q", form, confirm)
	}
}

func elementByID(t *testing.T, html, id string) string {
	t.Helper()
	marker := `id="` + id + `"`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", marker, html)
	}
	start := strings.LastIndex(html[:i], "<form")
	if start < 0 {
		t.Fatalf("%s is not on a form:\n%s", marker, html)
	}
	endRel := strings.Index(html[i:], "</form>")
	if endRel < 0 {
		t.Fatalf("%s form is not closed:\n%s", marker, html)
	}
	return html[start : i+endRel+len("</form>")]
}

func newQueuePage(t *testing.T, api *recordingClient) (*Server, *smartqueue.Scheduler) {
	t.Helper()
	sched := smartqueue.NewScheduler(api, smartqueue.Config{
		HalfLife:  time.Hour,
		StateFile: filepath.Join(t.TempDir(), "smart-queue.json"),
	})
	srv, err := NewServer(api, sched, 0)
	if err != nil {
		t.Fatal(err)
	}
	return srv, sched
}

func assertDataStatus(t *testing.T, pageHTML, text string) {
	t.Helper()
	const live = `<span id="live-status">Connecting…</span>`
	i := strings.Index(pageHTML, live)
	if i < 0 {
		t.Fatalf("#live-status missing:\n%s", pageHTML)
	}
	after := strings.TrimLeft(pageHTML[i+len(live):], " \t\r\n")
	want := `<span id="data-status">` + html.EscapeString(text) + `</span>`
	if !strings.HasPrefix(after, want) {
		shown := after
		if len(shown) > 120 {
			shown = shown[:120]
		}
		t.Fatalf("markup after #live-status = %q, want prefix %q", shown, want)
	}
	liveRegion := outerElementByID(t, pageHTML, "queue-live")
	if strings.Contains(liveRegion, `id="data-status"`) {
		t.Fatalf("#data-status is inside #queue-live:\n%s", liveRegion)
	}
}

func assertConnecting(t *testing.T, html string) {
	t.Helper()
	const open = `<span id="live-status">`
	i := strings.Index(html, open)
	if i < 0 {
		t.Fatalf("#live-status missing:\n%s", html)
	}
	rest := html[i+len(open):]
	end := strings.Index(rest, "</span>")
	if end < 0 || rest[:end] != "Connecting…" {
		got := rest
		if end >= 0 {
			got = rest[:end]
		}
		t.Fatalf("#live-status = %q, want Connecting…", got)
	}
	live := outerElementByID(t, html, "queue-live")
	if strings.Contains(live, `id="live-status"`) {
		t.Fatalf("#live-status is inside #queue-live:\n%s", live)
	}
}

func assertQueueLivePlusQuery(t *testing.T, pageHTML, snapshot, query string) {
	t.Helper()
	live := outerElementByID(t, pageHTML, "queue-live")
	escaped := html.EscapeString(query)
	withBreak := `<div class="error">` + escaped + `<br>`
	var without string
	if strings.Contains(live, withBreak) {
		without = strings.Replace(live, withBreak, `<div class="error">`, 1)
	} else {
		without = strings.Replace(live, `<div class="error">`+escaped+`</div>`, "", 1)
	}
	if without != snapshot {
		t.Fatalf("#queue-live without the query =\n%s\nwant BuildQueueView HTML\n%s", without, snapshot)
	}
	if !strings.Contains(errorBanner(t, live), escaped) {
		t.Fatalf("banner = %q, want %q", errorBanner(t, live), escaped)
	}
}

func outerElementByID(t *testing.T, html, id string) string {
	t.Helper()
	marker := `id="` + id + `"`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", marker, html)
	}
	start := strings.LastIndex(html[:i], "<div")
	if start < 0 {
		t.Fatalf("%s is not on a div:\n%s", marker, html)
	}
	rest := html[start:]
	depth := 0
	for pos := 0; pos < len(rest); {
		nextOpen := strings.Index(rest[pos:], "<div")
		nextClose := strings.Index(rest[pos:], "</div>")
		if nextClose < 0 {
			t.Fatalf("%s is not closed:\n%s", marker, html)
		}
		if nextOpen >= 0 && nextOpen < nextClose {
			depth++
			pos += nextOpen + len("<div")
			continue
		}
		depth--
		pos += nextClose + len("</div>")
		if depth == 0 {
			return rest[:pos]
		}
	}
	t.Fatalf("%s is not closed:\n%s", marker, html)
	return ""
}

func renderQueue(t *testing.T, srv *Server) string {
	t.Helper()
	return renderQueueURL(t, srv, "/queue")
}

func renderQueueURL(t *testing.T, srv *Server, rawURL string) string {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	rec := httptest.NewRecorder()
	srv.handleQueue(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, body:\n%s", rawURL, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func newBannerServer(t *testing.T, api *recordingClient, plan *smartqueue.Plan) *Server {
	t.Helper()
	return newSwitchServer(t, api, &stubScheduler{plan: plan})
}

func assertBannerTexts(t *testing.T, html string, texts ...string) {
	t.Helper()
	if n := strings.Count(html, `<div class="error">`); n != 1 {
		t.Fatalf(".error count = %d, want 1:\n%s", n, html)
	}
	banner := errorBanner(t, html)
	for _, text := range texts {
		if strings.Count(banner, text) != 1 {
			t.Fatalf("banner = %q, want %q once", banner, text)
		}
	}
}

func errorBanner(t *testing.T, html string) string {
	t.Helper()
	const open = `<div class="error">`
	i := strings.Index(html, open)
	if i < 0 {
		t.Fatalf("error banner missing:\n%s", html)
	}
	rest := html[i+len(open):]
	end := strings.Index(rest, "</div>")
	if end < 0 {
		t.Fatalf("error banner is not closed:\n%s", html)
	}
	return rest[:end]
}

func assignmentCells(t *testing.T, html string) []string {
	t.Helper()
	const open = `<td class="assignment">`
	var cells []string
	rest := html
	for {
		i := strings.Index(rest, open)
		if i < 0 {
			break
		}
		rest = rest[i+len(open):]
		end := strings.Index(rest, "</td>")
		if end < 0 {
			t.Fatalf("assignment cell is not closed:\n%s", html)
		}
		cells = append(cells, strings.TrimSpace(rest[:end]))
		rest = rest[end+len("</td>"):]
	}
	return cells
}

func assertSnapRow(t *testing.T, snap *smartqueue.Plan, id string, status smartqueue.Status, printerName string) {
	t.Helper()
	row, ok := snap.Rows[id]
	if !ok || row.Status != status || row.PrinterName != printerName {
		t.Fatalf("row %s = %+v, want status %s printer %q", id, row, status, printerName)
	}
}

func assertRenderDidNotMatch(t *testing.T, calls []string) {
	t.Helper()
	forbidden := map[string]struct{}{
		"group-matching":      {},
		"troubleshoot":        {},
		"get-settings":        {},
		"patch-settings":      {},
		"update-tags":         {},
		"update-printer-tags": {},
		"run-queue":           {},
	}
	var hit []string
	for _, call := range calls {
		if _, bad := forbidden[call]; bad {
			hit = append(hit, call)
		}
	}
	if len(hit) > 0 {
		t.Fatalf("render calls = %v, want no group matching, troubleshoot, settings, tag update, or queue run", calls)
	}
}

func queueFixture() *recordingClient {
	color := "#CC0000FF"
	parent := "parent-plate"
	return &recordingClient{
		jobs: []printago.PrintJob{
			sharedCopy("copy-old", 2*time.Hour),
			sharedCopy("copy-young", time.Hour),
			{
				ID:        "nameless",
				PartName:  "Nameless",
				Priority:  100,
				CreatedAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			},
			{
				ID:        "incompatible",
				PartName:  "Lonely",
				Priority:  100,
				CreatedAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			},
			{
				ID:          "child",
				ParentJobID: &parent,
				PartName:    "Child plate",
				Priority:    100,
				CreatedAt:   time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			},
			{
				ID:        "unreadable",
				PartName:  "Bad clock",
				Priority:  100,
				CreatedAt: "not-a-time",
			},
		},
		printers: []printago.Printer{
			{ID: "p-alpha", Name: "Alpha"},
			{ID: "printer-blank", Name: ""},
		},
		variants: []printago.MaterialVariant{{
			ID:         "var-crimson",
			MaterialID: "mat-pla",
			Name:       "Crimson",
			Color:      &color,
		}},
		materials: []printago.Material{{
			ID:    "mat-pla",
			Name:  "PLA Basic",
			Brand: "Bambu",
			Type:  "PLA",
		}},
		groups: printago.GroupMatchingResult{
			Groups: []printago.MatchGroup{
				{
					RepresentativePrintJobID: "incompatible",
					MemberPrintJobIDs:        []string{"incompatible", "child", "unreadable"},
					Printers:                 []printago.MatchPrinterVerdict{{PrinterID: "p-alpha", FirstFailedCheck: "material-match"}},
				},
				{
					RepresentativePrintJobID: "copy-old",
					MemberPrintJobIDs:        []string{"copy-old", "copy-young"},
					Printers: []printago.MatchPrinterVerdict{{
						PrinterID: "p-alpha",
						Matched:   true,
					}},
				},
				{
					RepresentativePrintJobID: "nameless",
					MemberPrintJobIDs:        []string{"nameless"},
					Printers: []printago.MatchPrinterVerdict{{
						PrinterID: "printer-blank",
						Matched:   true,
					}},
				},
			},
		},
	}
}

func sharedCopy(id string, age time.Duration) printago.PrintJob {
	return distinctCopy(id, age, "Plate 1")
}

func parkedJob(id string) printago.PrintJob {
	job := sharedCopy(id, time.Hour)
	job.RequiredPrinterTags = map[string]string{"user.tags": "&=buddy-hold"}
	return job
}

func assertSavedEnabled(t *testing.T, path string, enabled bool) {
	t.Helper()
	state, err := smartqueue.LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Enabled != enabled {
		t.Fatalf("enabled = %v, want %v", state.Enabled, enabled)
	}
}

func assertStillHeld(t *testing.T, api *recordingClient, id string) {
	t.Helper()
	var tags string
	found := false
	for _, job := range api.jobs {
		if job.ID == id {
			found = true
			tags = job.RequiredPrinterTags["user.tags"]
			break
		}
	}
	if !found || tags != "&=buddy-hold" {
		t.Fatalf("%s user.tags = %q, want &=buddy-hold", id, tags)
	}
	if api.callCount("set-user-tags") != 0 || api.callCount("update-tags") != 0 {
		t.Fatalf("tag writes = %v, want none while %s still has buddy-hold", api.callsCopy(), id)
	}
}

func distinctCopy(id string, age time.Duration, label string) printago.PrintJob {
	return printago.PrintJob{
		ID:        id,
		PartName:  "Widget",
		Label:     label,
		Priority:  100,
		CreatedAt: time.Now().UTC().Add(-age).Format(time.RFC3339),
		MaterialAssignments: printago.MaterialAssignments{
			"0": {{VariantID: "var-crimson", MaterialID: "mat-pla"}},
		},
	}
}

// recordingClient is a Printago client that records calls and serves one queue fixture.
type recordingClient struct {
	mu          sync.Mutex
	calls       []string
	moved       []string
	moveErr     error
	cancelErr   error
	settingsErr error
	jobs        []printago.PrintJob
	printers    []printago.Printer
	slots       []printago.PrinterSlot
	materials   []printago.Material
	variants    []printago.MaterialVariant
	groups      printago.GroupMatchingResult
	activeJobs  []printago.PrintJob
}

func (c *recordingClient) record(name string) {
	c.mu.Lock()
	c.calls = append(c.calls, name)
	c.mu.Unlock()
}

func (c *recordingClient) resetCalls() {
	c.mu.Lock()
	c.calls = nil
	c.mu.Unlock()
}

func (c *recordingClient) callsCopy() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.calls))
	copy(out, c.calls)
	return out
}

func (c *recordingClient) callCount(name string) int {
	n := 0
	for _, call := range c.callsCopy() {
		if call == name {
			n++
		}
	}
	return n
}

func (c *recordingClient) movedIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.moved...)
}

func (c *recordingClient) GetPrinters(context.Context) ([]printago.Printer, error) {
	c.record("get-printers")
	return c.printers, nil
}

func (c *recordingClient) GetPrinterSlots(context.Context) ([]printago.PrinterSlot, error) {
	c.record("get-slots")
	return c.slots, nil
}

func (c *recordingClient) GetMaterials(context.Context) ([]printago.Material, error) {
	c.record("get-materials")
	return c.materials, nil
}

func (c *recordingClient) GetMaterialVariants(context.Context) ([]printago.MaterialVariant, error) {
	c.record("get-variants")
	return c.variants, nil
}

func (c *recordingClient) UpdatePrinterTags(context.Context, string, []string) error {
	c.record("update-printer-tags")
	return nil
}

func (c *recordingClient) ConfirmPrinterReady(context.Context, string, bool) error {
	c.record("confirm-printer-ready")
	return nil
}

func (c *recordingClient) GetPrintJobs(context.Context) ([]printago.PrintJob, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "get-jobs")
	out := make([]printago.PrintJob, len(c.jobs))
	copy(out, c.jobs)
	return out, nil
}

func (c *recordingClient) GetPrintJob(context.Context, string) (printago.PrintJob, error) {
	return printago.PrintJob{}, nil
}

func (c *recordingClient) GetPrintJobsByStatus(context.Context, string) ([]printago.PrintJob, error) {
	return nil, nil
}

func (c *recordingClient) GetActivePrintJobs(context.Context) ([]printago.PrintJob, error) {
	return c.activeJobs, nil
}

func (c *recordingClient) GetPrintJobTelemetry(context.Context, string) (printago.PrintTelemetry, error) {
	return printago.PrintTelemetry{}, nil
}

func (c *recordingClient) GetPartMaterialAssignments(context.Context, string) ([]printago.PartMaterialAssignment, error) {
	c.record("get-part-assignments")
	return nil, nil
}

func (c *recordingClient) PausePrintJob(context.Context, string) error { return nil }

func (c *recordingClient) ResumePrintJob(context.Context, string) error { return nil }

func (c *recordingClient) SendPrinterCommand(context.Context, string, string) error { return nil }

func (c *recordingClient) SetChamberLight(context.Context, string, bool) error { return nil }

func (c *recordingClient) CancelPrintJob(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "cancel")
	if c.cancelErr != nil {
		return c.cancelErr
	}
	next := make([]printago.PrintJob, 0, len(c.jobs))
	for _, job := range c.jobs {
		if job.ID != id {
			next = append(next, job)
		}
	}
	c.jobs = next
	return nil
}

func (c *recordingClient) PrioritizePrintJob(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "prioritize")
	c.moved = append(c.moved, id)
	return c.moveErr
}

func (c *recordingClient) UpdatePrintJobTags(context.Context, string, map[string]string) error {
	c.record("update-tags")
	return nil
}

func (c *recordingClient) SetPrintJobUserTags(context.Context, []string, []string, []string) error {
	c.record("set-user-tags")
	return nil
}

func (c *recordingClient) GetStoreSettings(context.Context) (printago.StoreSettings, error) {
	c.record("get-settings")
	return printago.StoreSettings{}, nil
}

func (c *recordingClient) UpdateStoreSettings(context.Context, printago.StoreSettingsUpdate) error {
	c.record("patch-settings")
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settingsErr
}

func (c *recordingClient) GroupMatching(context.Context, []string) (printago.GroupMatchingResult, error) {
	c.record("group-matching")
	return c.groups, nil
}

func (c *recordingClient) MatchingTroubleshoot(context.Context, string) (printago.MatchingTroubleshootResult, error) {
	c.record("troubleshoot")
	return printago.MatchingTroubleshootResult{}, nil
}

func (c *recordingClient) RunQueue(context.Context) error {
	c.record("run-queue")
	return nil
}

func TestQueueHalfLife(t *testing.T) {
	api := &recordingClient{}
	srv, sched := newQueuePage(t, api)

	html := renderQueue(t, srv)
	form := elementByID(t, html, "half-life")
	if !strings.Contains(form, `action="/half-life"`) || !strings.Contains(form, `value="1h"`) {
		t.Fatalf("half-life form = %s, want action /half-life and value 1h", form)
	}

	rec := postForm(t, srv, "/half-life", url.Values{"halfLife": {"30m"}})
	assertSeeOther(t, rec, "/queue")
	if sched.HalfLife() != "30m" {
		t.Fatalf("HalfLife() = %q, want 30m", sched.HalfLife())
	}
	html = renderQueue(t, srv)
	if !strings.Contains(elementByID(t, html, "half-life"), `value="30m"`) {
		t.Fatalf("saved half-life missing from page:\n%s", html)
	}

	rec = postForm(t, srv, "/half-life", url.Values{"halfLife": {"abc"}})
	assertSeeOther(t, rec, "/queue?error=Invalid%20half-life%3A%20abc")
	if sched.HalfLife() != "30m" {
		t.Fatalf("HalfLife() = %q, want 30m after invalid save", sched.HalfLife())
	}
	html = renderQueueURL(t, srv, rec.Header().Get("Location"))
	assertBannerTexts(t, html, "Invalid half-life: abc")
	if !strings.Contains(elementByID(t, html, "half-life"), `value="30m"`) {
		t.Fatalf("invalid half-life changed the saved value:\n%s", html)
	}

	for _, raw := range []string{"", "0", "-1s"} {
		rec = postForm(t, srv, "/half-life", url.Values{"halfLife": {raw}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST halfLife=%q status = %d, want 303", raw, rec.Code)
		}
		if sched.HalfLife() != "30m" {
			t.Fatalf("HalfLife() = %q after %q, want 30m", sched.HalfLife(), raw)
		}
	}
}

const (
	inlineOldID   = "abcdef0123456789abcdef01"
	inlineYoungID = "abcdef0123456789abcdef02"
	inlineLowID   = "abcdef0123456789abcdef03"
)

func TestPrioritizeInline(t *testing.T) {
	api, sched, srv := prioritizeInlineFixture(t)
	if assignmentLabel(sched.Snapshot(), inlineOldID) != "1 \u00b7 Alpha" ||
		assignmentLabel(sched.Snapshot(), inlineYoungID) != "Waiting for a printer" {
		t.Fatalf("pre-click plan = %#v", sched.Snapshot().Rows)
	}
	ts := serveQueue(t, srv, sched)
	frames := dialQueue(t, ts)
	initial := awaitLive(t, frames)
	lowHeading := strings.Index(initial.HTML, "Low priority")
	lowRow := strings.Index(initial.HTML, `id="job-`+inlineLowID+`"`)
	if lowHeading < 0 || lowRow < lowHeading {
		t.Fatalf("low job is not in the low section:\n%s", initial.HTML)
	}

	rec := postInline(t, srv, "/prioritize-job", url.Values{"id": {inlineYoungID}})
	assertNoContent(t, rec)
	got := awaitSettled(t, frames)
	assertJobFrame(t, got, inlineYoungID, "normal", `<span id="assignment-order-`+inlineYoungID+`">1</span> `+"\u00b7 Alpha")
	assertJobFrame(t, got, inlineOldID, "normal", "Waiting for a printer")
	for _, msg := range got {
		if msg.ID == inlineLowID && msg.Section == "normal" {
			t.Fatalf("low job moved to normal: %+v", msg)
		}
	}
	if assignmentLabel(sched.Snapshot(), inlineYoungID) != "1 \u00b7 Alpha" ||
		assignmentLabel(sched.Snapshot(), inlineOldID) != "Waiting for a printer" ||
		strings.Contains(assignmentLabel(sched.Snapshot(), inlineLowID), "Alpha") {
		t.Fatalf("plan = %#v", sched.Snapshot().Rows)
	}
	if moved := api.movedIDs(); len(moved) != 1 || moved[0] != inlineYoungID {
		t.Fatalf("move-to-front = %#v, want [%s]", moved, inlineYoungID)
	}

	kept := maps.Clone(sched.Snapshot().Rows)
	rec = postInline(t, srv, "/prioritize-job", url.Values{"id": {inlineYoungID}})
	assertNoContent(t, rec)
	expectQuiet(t, frames)
	if !maps.Equal(kept, sched.Snapshot().Rows) {
		t.Fatalf("second click changed rows from %#v to %#v", kept, sched.Snapshot().Rows)
	}
	if moved := api.movedIDs(); len(moved) != 1 {
		t.Fatalf("move-to-front = %#v, want one call", moved)
	}
}

func TestPrioritizeInlineRejected(t *testing.T) {
	t.Run("invalid", func(t *testing.T) {
		api, sched, srv, path := prioritizeInlinePage(t)
		if err := sched.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		before, err := smartqueue.LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		ts := serveQueue(t, srv, sched)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)

		rec := postInline(t, srv, "/prioritize-job", url.Values{"id": {"nope"}})
		assertUnprocessable(t, rec, "invalid job id")
		expectQuiet(t, frames)
		after, err := smartqueue.LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(before.PrioritizedJobIDs, after.PrioritizedJobIDs) {
			t.Fatalf("marks = %#v, want %#v", after.PrioritizedJobIDs, before.PrioritizedJobIDs)
		}
		if len(api.movedIDs()) != 0 {
			t.Fatalf("move-to-front = %#v, want none", api.movedIDs())
		}
	})

	t.Run("save failure", func(t *testing.T) {
		api := prioritizeInlineClient()
		parent := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(parent, "smart-queue.json")
		sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Hour, StateFile: path})
		srv, err := NewServer(api, sched, 0)
		if err != nil {
			t.Fatal(err)
		}
		rec := postInline(t, srv, "/prioritize-job", url.Values{"id": {inlineYoungID}})
		assertUnprocessablePrefix(t, rec, "Failed to prioritize job: ")
		if len(api.movedIDs()) != 0 {
			t.Fatalf("move-to-front = %#v, want none", api.movedIDs())
		}
	})

	t.Run("move to front", func(t *testing.T) {
		api, sched, srv, path := prioritizeInlinePage(t)
		if err := sched.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		before := maps.Clone(sched.Snapshot().Rows)
		ts := serveQueue(t, srv, sched)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)
		api.moveErr = errors.New("disk full")

		rec := postInline(t, srv, "/prioritize-job", url.Values{"id": {inlineYoungID}})
		assertUnprocessable(t, rec, "Failed to prioritize job: disk full")
		expectQuiet(t, frames)
		state, err := smartqueue.LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(state.PrioritizedJobIDs) != 0 {
			t.Fatalf("marks = %#v, want none", state.PrioritizedJobIDs)
		}
		if !maps.Equal(before, sched.Snapshot().Rows) {
			t.Fatalf("plan changed from %#v to %#v", before, sched.Snapshot().Rows)
		}
		if moved := api.movedIDs(); len(moved) != 1 || moved[0] != inlineYoungID {
			t.Fatalf("move-to-front = %#v, want one call", moved)
		}
	})
}

func TestCancelInline(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{
		distinctCopy(inlineOldID, 2*time.Hour, "Plate 1"),
		distinctCopy(inlineYoungID, time.Hour, "Plate 2"),
	}}
	srv, _ := newQueuePage(t, api)
	ts := serveQueue(t, srv, nil)
	first := dialQueue(t, ts)
	second := dialQueue(t, ts)
	opening := awaitLive(t, first)
	awaitLive(t, second)
	if !strings.Contains(opening.HTML, `onsubmit="return confirm('Cancel this job?')"`) {
		t.Fatalf("cancel confirm missing:\n%s", opening.HTML)
	}

	rec := postInline(t, srv, "/cancel-job", url.Values{"id": {inlineYoungID}})
	assertNoContent(t, rec)
	assertRemoved(t, awaitSettled(t, first), inlineYoungID)
	assertRemoved(t, awaitSettled(t, second), inlineYoungID)

	rec = postInline(t, srv, "/cancel-job", url.Values{"id": {inlineOldID}})
	assertNoContent(t, rec)
	assertEmptySnapshot(t, awaitSettled(t, first))
	assertEmptySnapshot(t, awaitSettled(t, second))

	t.Run("without header", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
		srv, _ := newQueuePage(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)
		rec := postForm(t, srv, "/cancel-job", url.Values{"id": {inlineOldID}})
		assertSeeOther(t, rec, "/queue")
		assertEmptySnapshot(t, awaitSettled(t, frames))
	})
}

// contextJobsClient fails GetPrintJobs when ctx is already done, as the Printago client does.
type contextJobsClient struct {
	*recordingClient
}

func (c contextJobsClient) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.recordingClient.GetPrintJobs(ctx)
}

// refreshRead is the context a refresh passed into GetPrintJobs, and that
// context's error sampled before the read returns. Refresh cancels its
// timeout when it returns, so the sample has to be taken inside the call.
type refreshRead struct {
	ctx context.Context
	err error
}

// refreshDeadlineClient reports the context of the first GetPrintJobs after arm.
type refreshDeadlineClient struct {
	*recordingClient
	mu    sync.Mutex
	armed bool
	got   chan refreshRead
}

func (c *refreshDeadlineClient) arm() {
	c.mu.Lock()
	c.armed = true
	c.mu.Unlock()
}

func (c *refreshDeadlineClient) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.mu.Lock()
	armed := c.armed
	if armed {
		c.armed = false
	}
	c.mu.Unlock()
	if armed {
		c.got <- refreshRead{ctx: ctx, err: ctx.Err()}
	}
	return c.recordingClient.GetPrintJobs(ctx)
}

func newContextJobServer(t *testing.T, api *recordingClient) *Server {
	t.Helper()
	srv, err := NewServer(contextJobsClient{recordingClient: api}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// cancelOnHeader cancels the request after CancelPrintJob has returned and the
// handler is writing the status, before Hub.Refresh reads.
type cancelOnHeader struct {
	http.ResponseWriter
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnHeader) WriteHeader(status int) {
	c.once.Do(c.cancel)
	c.ResponseWriter.WriteHeader(status)
}

func postCancelThenAbort(t *testing.T, srv *Server, form url.Values, inline bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/cancel-job", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if inline {
		req.Header.Set("X-Buddy-Inline", "1")
	}
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(&cancelOnHeader{ResponseWriter: rec, cancel: cancel}, req)
	return rec
}

func assertNoLoadError(t *testing.T, frames []LiveMessage) {
	t.Helper()
	for _, msg := range frames {
		if strings.Contains(msg.HTML, "Failed to load") {
			t.Fatalf("load-error snapshot:\n%s", msg.HTML)
		}
	}
}

func TestCancelRefreshIgnoresAbortedRequest(t *testing.T) {
	t.Run("inline remove", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{
			distinctCopy(inlineOldID, 2*time.Hour, "Plate 1"),
			distinctCopy(inlineYoungID, time.Hour, "Plate 2"),
		}}
		srv := newContextJobServer(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)

		rec := postCancelThenAbort(t, srv, url.Values{"id": {inlineYoungID}}, true)
		assertNoContent(t, rec)
		got := awaitSettled(t, frames)
		assertNoLoadError(t, got)
		assertRemoved(t, got, inlineYoungID)
	})

	t.Run("inline last row", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
		srv := newContextJobServer(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)

		rec := postCancelThenAbort(t, srv, url.Values{"id": {inlineOldID}}, true)
		assertNoContent(t, rec)
		got := awaitSettled(t, frames)
		assertNoLoadError(t, got)
		assertEmptySnapshot(t, got)
	})

	t.Run("redirect", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
		srv := newContextJobServer(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)

		rec := postCancelThenAbort(t, srv, url.Values{"id": {inlineOldID}}, false)
		assertSeeOther(t, rec, "/queue")
		got := awaitSettled(t, frames)
		assertNoLoadError(t, got)
		assertEmptySnapshot(t, got)
	})
}

func TestCancelRefreshUsesDetachedDeadline(t *testing.T) {
	api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
	client := &refreshDeadlineClient{recordingClient: api, got: make(chan refreshRead)}
	srv, err := NewServer(client, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ts := serveQueue(t, srv, nil)
	frames := dialQueue(t, ts)
	awaitLive(t, frames)
	client.arm()

	reqCtx, reqCancel := context.WithCancel(context.Background())
	t.Cleanup(reqCancel)
	form := url.Values{"id": {inlineOldID}}
	req := httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/cancel-job", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Buddy-Inline", "1")
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(&cancelOnHeader{ResponseWriter: rec, cancel: reqCancel}, req)
	assertNoContent(t, rec)
	if err := reqCtx.Err(); err == nil {
		t.Fatal("request context still live")
	}

	var read refreshRead
	select {
	case read = <-client.got:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel refresh did not read")
	}
	deadline, ok := read.ctx.Deadline()
	if !ok {
		t.Fatal("refresh context has no deadline")
	}
	remaining := time.Until(deadline)
	if remaining < 9*time.Second || remaining > 10*time.Second {
		t.Fatalf("refresh deadline remaining = %s, want 10s", remaining)
	}
	if read.err != nil {
		t.Fatalf("refresh context = %v, want a live context detached from the aborted request", read.err)
	}

	got := awaitSettled(t, frames)
	assertNoLoadError(t, got)
	assertEmptySnapshot(t, got)
}

func TestCancelReturnsBeforeSocketWrite(t *testing.T) {
	t.Run("inline", func(t *testing.T) {
		assertCancelReturnsBeforeWrite(t, true)
	})
	t.Run("redirect", func(t *testing.T) {
		assertCancelReturnsBeforeWrite(t, false)
	})
}

func assertCancelReturnsBeforeWrite(t *testing.T, inline bool) {
	t.Helper()
	api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
	srv, _ := newQueuePage(t, api)
	ts := serveQueue(t, srv, nil)
	frames := dialQueue(t, ts)
	awaitLive(t, frames)

	_, release := pauseNextLiveWrite(t, srv.hub)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		if inline {
			done <- postInline(t, srv, "/cancel-job", url.Values{"id": {inlineOldID}})
			return
		}
		done <- postForm(t, srv, "/cancel-job", url.Values{"id": {inlineOldID}})
	}()
	select {
	case rec := <-done:
		if inline {
			assertNoContent(t, rec)
		} else {
			assertSeeOther(t, rec, "/queue")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("cancel handler waited for the socket write")
	}
	release()
	assertEmptySnapshot(t, awaitSettled(t, frames))
}

func TestCancelInlineRejected(t *testing.T) {
	t.Run("printago error", func(t *testing.T) {
		api := &recordingClient{
			jobs:      []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)},
			cancelErr: errors.New("disk full"),
		}
		srv, _ := newQueuePage(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)
		api.resetCalls()

		rec := postInline(t, srv, "/cancel-job", url.Values{"id": {inlineOldID}})
		assertUnprocessable(t, rec, "Failed to cancel job: disk full")
		expectQuiet(t, frames)
		if api.callCount("cancel") != 1 || api.callCount("get-jobs") != 0 {
			t.Fatalf("calls = %v, want cancel and no refresh", api.callsCopy())
		}
		if len(api.jobs) != 1 {
			t.Fatalf("jobs = %#v, want the row kept", api.jobs)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
		srv, _ := newQueuePage(t, api)
		ts := serveQueue(t, srv, nil)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)
		api.resetCalls()

		rec := postInline(t, srv, "/cancel-job", url.Values{"id": {"nope"}})
		assertUnprocessable(t, rec, "invalid job id")
		expectQuiet(t, frames)
		if api.callCount("cancel") != 0 || api.callCount("get-jobs") != 0 {
			t.Fatalf("calls = %v, want no cancel and no refresh", api.callsCopy())
		}
	})

	t.Run("without header", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy(inlineOldID, time.Hour)}}
		srv, _ := newQueuePage(t, api)
		rec := postForm(t, srv, "/cancel-job", url.Values{"id": {"nope"}})
		assertSeeOther(t, rec, "/queue?error=invalid+job+id")
		if api.callCount("cancel") != 0 {
			t.Fatalf("calls = %v, want no cancel", api.callsCopy())
		}
	})
}

func TestSmartQueueInline(t *testing.T) {
	t.Run("on and off", func(t *testing.T) {
		api := queueFixture()
		srv, sched := newQueuePage(t, api)
		if err := sched.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		ts := serveQueue(t, srv, sched)
		frames := dialQueue(t, ts)
		initial := awaitLive(t, frames)
		if !strings.Contains(initial.HTML, "Smart queue: Off") || !strings.Contains(initial.HTML, "Best Matching Printers") {
			t.Fatalf("initial frame = %s", initial.HTML)
		}
		if !strings.Contains(initial.HTML, `onsubmit="return confirm('`+confirmTurnOn+`')"`) {
			t.Fatalf("turn-on confirm missing:\n%s", initial.HTML)
		}

		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"on"}})
		assertNoContent(t, rec)
		onHTML := awaitHTML(t, frames, "Smart queue: On", ">Prioritize<", `class="assignment"><span id="assignment-order-copy-old">1</span> `+"\u00b7 Alpha")
		if strings.Contains(onHTML, "Best Matching Printers") || strings.Contains(onHTML, `class="printer-list"`) {
			t.Fatalf("best-matching column still present:\n%s", onHTML)
		}
		if !strings.Contains(onHTML, `onsubmit="return confirm('`+confirmTurnOff+`')"`) {
			t.Fatalf("turn-off confirm missing:\n%s", onHTML)
		}
		drainQuiet(t, frames, 200*time.Millisecond)

		rec = postInline(t, srv, "/smart-queue", url.Values{"enabled": {"off"}})
		assertNoContent(t, rec)
		snap := sched.Snapshot()
		if snap == nil || len(snap.Rows) == 0 {
			t.Fatalf("Snapshot() = %+v, want the cached plan", snap)
		}
		offHTML := awaitHTML(t, frames, "Smart queue: Off", "Best Matching Printers", ">Prioritize<")
		if !strings.Contains(offHTML, "<th>Assignment</th>") {
			t.Fatalf("assignment column missing:\n%s", offHTML)
		}
		got := assignmentCells(t, offHTML)
		want := []string{
			`<span id="assignment-order-copy-old">1</span> ` + "\u00b7 Alpha",
			`<span id="assignment-order-nameless">2</span> ` + "\u00b7 printer-blank",
			"No compatible printer",
			"Part of a merged plate",
			"Unreadable job age",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("assignment cells = %#v, want %#v\n%s", got, want, offHTML)
		}
		if !strings.Contains(offHTML, `onsubmit="return confirm('`+confirmTurnOn+`')"`) {
			t.Fatalf("turn-on confirm missing:\n%s", offHTML)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		api := &recordingClient{}
		srv, _, path := newStatefulQueue(t, api)
		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"maybe"}})
		assertUnprocessable(t, rec, "invalid smart queue value")
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("state file stat = %v, want missing", statErr)
		}
	})

	t.Run("enable error", func(t *testing.T) {
		_, stub, srv := smartQueuePostFixture(t, errors.New("disk full"))
		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"on"}})
		assertUnprocessable(t, rec, "Smart queue update failed: disk full")
		if stub.enables != 1 || stub.disables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Enable once", stub.enables, stub.disables)
		}
	})

	t.Run("disable error", func(t *testing.T) {
		_, stub, srv := smartQueuePostFixture(t, errors.New("tags stuck"))
		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"off"}})
		assertUnprocessable(t, rec, "Smart queue update failed: tags stuck")
		if stub.disables != 1 || stub.enables != 0 {
			t.Fatalf("Enable calls = %d, Disable calls = %d, want Disable once", stub.enables, stub.disables)
		}
	})

	t.Run("off while parked", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{parkedJob("held-job")}}
		srv, sched, path := newStatefulQueue(t, api)
		if err := sched.Enable(context.Background()); err != nil {
			t.Fatalf("Enable() error = %v", err)
		}
		ts := serveQueue(t, srv, sched)
		frames := dialQueue(t, ts)
		initial := awaitLive(t, frames)
		if !strings.Contains(initial.HTML, "Smart queue: On") {
			t.Fatalf("initial frame = %s", initial.HTML)
		}
		api.resetCalls()

		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"off"}})
		assertNoContent(t, rec)
		assertSavedEnabled(t, path, false)
		if api.callCount("patch-settings") != 1 {
			t.Fatalf("settings calls = %d, want 1", api.callCount("patch-settings"))
		}
		assertStillHeld(t, api, "held-job")
		offHTML := awaitHTML(t, frames, "Smart queue: Off", "confirm('"+confirmTurnOn+"')")
		if strings.Contains(offHTML, "Smart queue: On") {
			t.Fatalf("button stayed on:\n%s", offHTML)
		}
	})

	t.Run("settings failure shows the saved choice", func(t *testing.T) {
		api := &recordingClient{jobs: []printago.PrintJob{parkedJob("held-job")}}
		srv, sched, path := newStatefulQueue(t, api)
		ts := serveQueue(t, srv, sched)
		frames := dialQueue(t, ts)
		awaitLive(t, frames)
		api.settingsErr = errors.New("disk full")

		rec := postInline(t, srv, "/smart-queue", url.Values{"enabled": {"on"}})
		assertUnprocessable(t, rec, "Smart queue update failed: disk full")
		assertSavedEnabled(t, path, true)
		assertStillHeld(t, api, "held-job")
		onHTML := awaitHTML(t, frames, "Smart queue: On", "confirm('"+confirmTurnOff+"')")
		if strings.Contains(onHTML, "Smart queue: Off") {
			t.Fatalf("button stayed off:\n%s", onHTML)
		}
	})
}

func TestHalfLifeInline(t *testing.T) {
	api := &recordingClient{}
	srv, sched := newQueuePage(t, api)

	rec := postInline(t, srv, "/half-life", url.Values{"halfLife": {"30m"}})
	assertNoContent(t, rec)
	if sched.HalfLife() != "30m" {
		t.Fatalf("HalfLife() = %q, want 30m", sched.HalfLife())
	}

	rec = postInline(t, srv, "/half-life", url.Values{"halfLife": {"abc"}})
	assertUnprocessable(t, rec, "Invalid half-life: abc")
	if sched.HalfLife() != "30m" {
		t.Fatalf("HalfLife() = %q, want 30m after invalid save", sched.HalfLife())
	}

	bare, err := NewServer(api, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec = postInline(t, bare, "/half-life", url.Values{"halfLife": {"45m"}})
	assertUnprocessable(t, rec, "Failed to save half-life: smart queue is not running")

	t.Run("save failure", func(t *testing.T) {
		api := &recordingClient{}
		parent := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(parent, "smart-queue.json")
		sched := smartqueue.NewScheduler(api, smartqueue.Config{HalfLife: time.Hour, StateFile: path})
		srv, err := NewServer(api, sched, 0)
		if err != nil {
			t.Fatal(err)
		}
		rec := postInline(t, srv, "/half-life", url.Values{"halfLife": {"30m"}})
		assertUnprocessablePrefix(t, rec, "Failed to save half-life: ")
		if sched.HalfLife() != "1h" {
			t.Fatalf("HalfLife() = %q, want 1h", sched.HalfLife())
		}
	})

	t.Run("transport", func(t *testing.T) {
		page, _ := newQueuePage(t, &recordingClient{})
		for _, path := range []string{"/smart-queue", "/prioritize-job", "/cancel-job", "/half-life"} {
			for _, inline := range []bool{false, true} {
				rec := postRaw(t, page, http.MethodGet, path, "", "", inline)
				assertStatusText(t, rec, http.StatusMethodNotAllowed, "method not allowed")
				rec = postRaw(t, page, http.MethodPost, path, strings.Repeat("x", 1025), "application/x-www-form-urlencoded", inline)
				assertStatusText(t, rec, http.StatusBadRequest, "bad request")
				rec = postRaw(t, page, http.MethodPost, path, "halfLife=%zz", "application/x-www-form-urlencoded", inline)
				assertStatusText(t, rec, http.StatusBadRequest, "bad request")
			}
		}
	})
}

func prioritizeInlineFixture(t *testing.T) (*recordingClient, *smartqueue.Scheduler, *Server) {
	t.Helper()
	api, sched, srv, _ := prioritizeInlinePage(t)
	if err := sched.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	return api, sched, srv
}

func prioritizeInlinePage(t *testing.T) (*recordingClient, *smartqueue.Scheduler, *Server, string) {
	t.Helper()
	api := prioritizeInlineClient()
	srv, sched, path := newStatefulQueue(t, api)
	return api, sched, srv, path
}

func prioritizeInlineClient() *recordingClient {
	low := sharedCopy(inlineLowID, 3*time.Hour)
	low.Priority = 1000
	low.PartName = "Filler"
	return &recordingClient{
		jobs: []printago.PrintJob{
			distinctCopy(inlineYoungID, time.Hour, "Plate 2"),
			distinctCopy(inlineOldID, 2*time.Hour, "Plate 1"),
			low,
		},
		printers: []printago.Printer{{ID: "p-alpha", Name: "Alpha"}},
		groups: printago.GroupMatchingResult{
			Groups: []printago.MatchGroup{{
				RepresentativePrintJobID: inlineYoungID,
				MemberPrintJobIDs:        []string{inlineYoungID, inlineOldID, inlineLowID},
				Printers: []printago.MatchPrinterVerdict{{
					PrinterID: "p-alpha",
					Matched:   true,
				}},
			}},
		},
	}
}

func newStatefulQueue(t *testing.T, api *recordingClient) (*Server, *smartqueue.Scheduler, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	sched := smartqueue.NewScheduler(api, smartqueue.Config{
		HalfLife:  time.Hour,
		StateFile: path,
	})
	srv, err := NewServer(api, sched, 0)
	if err != nil {
		t.Fatal(err)
	}
	return srv, sched, path
}

func postInline(t *testing.T, srv *Server, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return postRaw(t, srv, http.MethodPost, path, form.Encode(), "application/x-www-form-urlencoded", true)
}

func postRaw(t *testing.T, srv *Server, method, path, body, contentType string, inline bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if inline {
		req.Header.Set("X-Buddy-Inline", "1")
	}
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	return rec
}

func assertNoContent(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body: %q", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("Location = %q, want none", loc)
	}
}

func assertUnprocessable(t *testing.T, rec *httptest.ResponseRecorder, body string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if rec.Body.String() != body {
		t.Fatalf("body = %q, want %q", rec.Body.String(), body)
	}
}

func assertUnprocessablePrefix(t *testing.T, rec *httptest.ResponseRecorder, prefix string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if !strings.HasPrefix(rec.Body.String(), prefix) || rec.Body.String() == prefix {
		t.Fatalf("body = %q, want prefix %q", rec.Body.String(), prefix)
	}
}

func assertStatusText(t *testing.T, rec *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("status = %d, want %d; body: %q", rec.Code, code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != body {
		t.Fatalf("body = %q, want %q", rec.Body.String(), body)
	}
}

func serveQueue(t *testing.T, srv *Server, sched *smartqueue.Scheduler) *httptest.Server {
	t.Helper()
	hub := NewHub(srv)
	if sched != nil {
		sched.SetPlanListener(hub.PlanListener())
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go hub.Start(ctx)
	return newLiveHTTP(t, srv)
}

func dialQueue(t *testing.T, ts *httptest.Server) <-chan LiveMessage {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn, resp, err := websocket.Dial(ctx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		body := ""
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(resp.Body)
			body = string(b)
			resp.Body.Close()
		}
		t.Fatalf("dial: %v body %s", err, body)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	return collectLive(t, conn)
}

func awaitSettled(t *testing.T, frames <-chan LiveMessage) []LiveMessage {
	t.Helper()
	var msgs []LiveMessage
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case msg, ok := <-frames:
			if !ok {
				t.Fatal("socket closed")
			}
			msgs = append(msgs, msg)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(400 * time.Millisecond)
		case <-timer.C:
			if len(msgs) == 0 {
				t.Fatal("no frame")
			}
			return msgs
		}
	}
}

func awaitHTML(t *testing.T, frames <-chan LiveMessage, parts ...string) string {
	t.Helper()
	deadline := time.After(3 * time.Second)
	var last string
	for {
		select {
		case msg, ok := <-frames:
			if !ok {
				t.Fatal("socket closed")
			}
			last = msg.HTML
			if containsAll(last, parts) {
				return last
			}
		case <-deadline:
			t.Fatalf("frame missing %q, last:\n%s", parts, last)
		}
	}
}

func containsAll(html string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(html, part) {
			return false
		}
	}
	return true
}

func drainQuiet(t *testing.T, frames <-chan LiveMessage, d time.Duration) {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case _, ok := <-frames:
			if !ok {
				t.Fatal("socket closed")
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		case <-timer.C:
			return
		}
	}
}

func expectQuiet(t *testing.T, frames <-chan LiveMessage) {
	t.Helper()
	select {
	case msg, ok := <-frames:
		if !ok {
			t.Fatal("socket closed")
		}
		t.Fatalf("unexpected frame: %+v html %s", msg, msg.HTML)
	case <-time.After(200 * time.Millisecond):
	}
}

func assertJobFrame(t *testing.T, frames []LiveMessage, id, section, assignment string) {
	t.Helper()
	for _, msg := range frames {
		if msg.Type == "upsert" && msg.ID == id {
			if msg.Section != section || !strings.Contains(msg.HTML, `class="assignment">`+assignment) {
				t.Fatalf("upsert %s = section %q html %s, want %s %s", id, msg.Section, msg.HTML, section, assignment)
			}
			return
		}
		if msg.Type == "snapshot" && strings.Contains(msg.HTML, `id="job-`+id+`"`) &&
			strings.Contains(msg.HTML, `class="assignment">`+assignment) {
			return
		}
	}
	t.Fatalf("frames missing %s as %s in %s: %#v", id, assignment, section, frames)
}

func assertRemoved(t *testing.T, frames []LiveMessage, id string) {
	t.Helper()
	if _, ok := liveFrame(frames, "remove", id); ok {
		return
	}
	t.Fatalf("frames = %#v, want remove %s", frames, id)
}

func TestSmartQueueErrorRedaction(t *testing.T) {
	logs := captureLogs(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private-body", http.StatusForbidden)
	}))
	defer upstream.Close()
	api := printago.NewClientWithBaseURL("private-key", "private-store", upstream.URL)
	srv := newSwitchServer(t, api, smartqueue.NewScheduler(api, smartqueue.Config{StateFile: filepath.Join(t.TempDir(), "state.json")}))
	rec := postSmartQueue(t, srv, "on")
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect, got %d %v", rec.Code, err)
	}
	for _, got := range []string{logs.String(), location.Query().Get("error")} {
		if strings.Contains(got, "private") || !strings.Contains(got, "API error 403 for GET /v1/settings/store") {
			t.Errorf("expected redacted settings error, got %q", got)
		}
	}
}
