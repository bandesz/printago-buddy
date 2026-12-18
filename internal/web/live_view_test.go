package web

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestBuildQueueView(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		api := richViewClient()
		plan := &smartqueue.Plan{Rows: map[string]smartqueue.Row{
			"normal-b": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned},
			"low-a":    {Status: smartqueue.StatusWaiting},
		}}
		srv := newViewServer(t, api, plan)

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Banner != "" || view.SmartQueueOn || view.TableAbsent || !view.Divider {
			t.Fatalf("view = %+v, want no banner, smart queue off, table present, divider present", view)
		}
		wantIDs := []string{"normal-b", "normal-c", "parented", "from-part", "low-a"}
		wantSections := []string{"normal", "normal", "normal", "normal", "low"}
		if len(view.Rows) != len(wantIDs) {
			t.Fatalf("rows = %d, want %d", len(view.Rows), len(wantIDs))
		}
		for i, row := range view.Rows {
			if row.ID != wantIDs[i] || row.Section != wantSections[i] {
				t.Fatalf("row %d = %s/%s, want %s/%s", i, row.ID, row.Section, wantIDs[i], wantSections[i])
			}
		}
		if strings.Index(view.SnapshotHTML, `id="smart-queue-toggle"`) > strings.Index(view.SnapshotHTML, "<table>") {
			t.Fatalf("toggle is not before the table:\n%s", view.SnapshotHTML)
		}
		got := assignmentCells(t, view.SnapshotHTML)
		want := []string{"Alpha", "Calculating…", "Calculating…", "Calculating…", "Waiting for a printer"}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("assignment cells = %#v, want %#v", got, want)
		}
		normal := rowByID(t, view, "normal-b")
		plain := rowByID(t, view, "normal-c")
		fromPart := rowByID(t, view, "from-part")
		if !strings.Contains(normal.HTML, "filament-chip") || !strings.Contains(normal.HTML, "Crimson") {
			t.Fatalf("sku filament chip missing:\n%s", normal.HTML)
		}
		if !strings.Contains(fromPart.HTML, "filament-chip") || !strings.Contains(fromPart.HTML, "Crimson") {
			t.Fatalf("part-assignment filament chip missing:\n%s", fromPart.HTML)
		}
		if strings.Contains(plain.HTML, "filament-chip") {
			t.Fatalf("job without filaments rendered a chip:\n%s", plain.HTML)
		}
		if strings.Contains(normal.HTML, "Zulu") || !strings.Contains(plain.HTML, "Zulu") {
			t.Fatalf("best match = normal %q, plain %q", normal.HTML, plain.HTML)
		}
		if !strings.Contains(view.SnapshotHTML, "Filament Matches") || !strings.Contains(normal.HTML, `class="printer-list"`) {
			t.Fatalf("best-matching cell missing while smart queue is off:\n%s", view.SnapshotHTML)
		}
		if !strings.Contains(normal.HTML, ">Prioritize<") || !strings.Contains(normal.HTML, ">Cancel<") {
			t.Fatalf("row actions missing:\n%s", normal.HTML)
		}
		normalAt := strings.Index(view.SnapshotHTML, `id="job-normal-b"`)
		dividerAt := strings.Index(view.SnapshotHTML, ">Low priority<")
		lowAt := strings.Index(view.SnapshotHTML, `id="job-low-a"`)
		if normalAt < 0 || dividerAt < 0 || lowAt < 0 || normalAt >= dividerAt || dividerAt >= lowAt {
			t.Fatalf("divider is not between normal and low rows:\n%s", view.SnapshotHTML)
		}
		if strings.Contains(view.SnapshotHTML, "No pending print jobs.") {
			t.Fatalf("empty copy shown with jobs:\n%s", view.SnapshotHTML)
		}
		assertViewCalls(t, api, "get-jobs", "get-printers", "get-slots", "get-materials", "get-variants", "get-part-assignments")
	})

	t.Run("smart queue on hides best match", func(t *testing.T) {
		api := richViewClient()
		plan := &smartqueue.Plan{
			Enabled: true,
			Rows: map[string]smartqueue.Row{
				"normal-b": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned},
			},
		}
		srv := newViewServer(t, api, plan)

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if !view.SmartQueueOn {
			t.Fatal("SmartQueueOn = false, want true")
		}
		if strings.Contains(view.SnapshotHTML, "Filament Matches") ||
			strings.Contains(view.SnapshotHTML, `class="printer-list"`) ||
			strings.Contains(view.SnapshotHTML, "Zulu") {
			t.Fatalf("best-matching cell present while smart queue is on:\n%s", view.SnapshotHTML)
		}
		if !strings.Contains(rowByID(t, view, "normal-b").HTML, "Alpha") {
			t.Fatalf("assignment missing while smart queue is on:\n%s", view.SnapshotHTML)
		}
	})

	t.Run("empty", func(t *testing.T) {
		api := &viewClient{}
		srv := newViewServer(t, api, nil)

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Banner != "" || view.SmartQueueOn || !view.TableAbsent || view.Divider || len(view.Rows) != 0 {
			t.Fatalf("view = %+v, want an empty table-absent view", view)
		}
		if !strings.Contains(view.SnapshotHTML, "No pending print jobs.") || strings.Contains(view.SnapshotHTML, "<table>") {
			t.Fatalf("empty queue = %s", view.SnapshotHTML)
		}
		assertViewCalls(t, api, "get-jobs", "get-printers", "get-slots", "get-materials", "get-variants")
	})

	t.Run("plan error", func(t *testing.T) {
		api := richViewClient()
		plan := &smartqueue.Plan{
			Err: "poll failed",
			Rows: map[string]smartqueue.Row{
				"normal-b": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned},
			},
		}
		srv := newViewServer(t, api, plan)

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Banner != "poll failed" || view.TableAbsent || len(view.Rows) == 0 {
			t.Fatalf("view banner = %q tableAbsent = %v rows = %d", view.Banner, view.TableAbsent, len(view.Rows))
		}
		if !strings.Contains(view.SnapshotHTML, "<table>") || !strings.Contains(rowByID(t, view, "normal-b").HTML, "Alpha") {
			t.Fatalf("plan error dropped the table or assignment:\n%s", view.SnapshotHTML)
		}
	})

	t.Run("plan error with no jobs", func(t *testing.T) {
		api := &viewClient{}
		srv := newViewServer(t, api, &smartqueue.Plan{Err: "poll failed"})

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Banner != "poll failed" || !view.TableAbsent || len(view.Rows) != 0 {
			t.Fatalf("view = %+v, want banner and no table", view)
		}
		if strings.Contains(view.SnapshotHTML, "No pending print jobs.") || strings.Contains(view.SnapshotHTML, "<table>") {
			t.Fatalf("empty copy or table shown with plan error:\n%s", view.SnapshotHTML)
		}
	})

	t.Run("part assignment error", func(t *testing.T) {
		api := richViewClient()
		api.partErr = errors.New("disk full")
		logs := captureLogs(t)
		srv := newViewServer(t, api, &smartqueue.Plan{})

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Banner != "" || strings.Contains(view.SnapshotHTML, "disk full") {
			t.Fatalf("part-assignment error became a banner:\n%s", view.SnapshotHTML)
		}
		fromPart := rowByID(t, view, "from-part")
		if strings.Contains(fromPart.HTML, "filament-chip") || strings.Contains(fromPart.HTML, "Crimson") {
			t.Fatalf("failed part assignment still rendered filaments:\n%s", fromPart.HTML)
		}
		sku := rowByID(t, view, "normal-b")
		if !strings.Contains(sku.HTML, "filament-chip") || !strings.Contains(sku.HTML, "Crimson") {
			t.Fatalf("sku filaments were cleared:\n%s", sku.HTML)
		}
		logged := logs.String()
		if !strings.Contains(logged, "failed to fetch part material assignments") ||
			!strings.Contains(logged, "from-part") ||
			!strings.Contains(logged, "disk full") {
			t.Fatalf("warning log = %q", logged)
		}
	})

	t.Run("load error", func(t *testing.T) {
		tests := []struct {
			name   string
			set    func(*viewClient)
			banner string
			calls  []string
		}{
			{
				name:   "jobs",
				set:    func(c *viewClient) { c.jobsErr = errors.New("disk full") },
				banner: "Failed to load print jobs: disk full",
				calls:  []string{"get-jobs"},
			},
			{
				name:   "printers",
				set:    func(c *viewClient) { c.printersErr = errors.New("disk full") },
				banner: "Failed to load printers: disk full",
				calls:  []string{"get-jobs", "get-printers"},
			},
			{
				name:   "slots",
				set:    func(c *viewClient) { c.slotsErr = errors.New("disk full") },
				banner: "Failed to load printer slots: disk full",
				calls:  []string{"get-jobs", "get-printers", "get-slots"},
			},
			{
				name:   "materials",
				set:    func(c *viewClient) { c.materialsErr = errors.New("disk full") },
				banner: "Failed to load materials: disk full",
				calls:  []string{"get-jobs", "get-printers", "get-slots", "get-materials"},
			},
			{
				name:   "variants",
				set:    func(c *viewClient) { c.variantsErr = errors.New("disk full") },
				banner: "Failed to load material variants: disk full",
				calls:  []string{"get-jobs", "get-printers", "get-slots", "get-materials", "get-variants"},
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				api := richViewClient()
				test.set(api)
				srv := newViewServer(t, api, &smartqueue.Plan{Enabled: true, Err: "poll failed"})

				view := srv.BuildQueueView(context.Background(), nil)

				assertQueueViewShape(t, view)
				if view.Banner != test.banner || !view.TableAbsent || len(view.Rows) != 0 || !view.SmartQueueOn {
					t.Fatalf("view banner = %q tableAbsent = %v rows = %d smart = %v, want %q and no table",
						view.Banner, view.TableAbsent, len(view.Rows), view.SmartQueueOn, test.banner)
				}
				if strings.Contains(view.SnapshotHTML, "<table>") ||
					strings.Contains(view.SnapshotHTML, "No pending print jobs.") ||
					strings.Contains(view.SnapshotHTML, "poll failed") ||
					strings.Contains(view.SnapshotHTML, `id="job-`) {
					t.Fatalf("load error rendered a table, empty copy, or the plan error:\n%s", view.SnapshotHTML)
				}
				assertViewCalls(t, api, test.calls...)
			})
		}
	})

	t.Run("load error keeps previous rows", func(t *testing.T) {
		api := richViewClient()
		api.printersErr = errors.New("disk full")
		srv := newViewServer(t, api, &smartqueue.Plan{Err: "poll failed"})
		previous := &QueueView{
			Banner:       "poll failed",
			SmartQueueOn: true,
			Divider:      true,
			SnapshotHTML: `<div id="queue-live">stale-snapshot</div>`,
			Rows: []QueueRow{
				{ID: "keep-me", Section: "normal", HTML: `<tr id="job-keep-me"><td>kept-row</td></tr>`},
				{ID: "low-keep", Section: "low", HTML: `<tr id="job-low-keep"><td>low-kept</td></tr>`},
			},
		}

		view := srv.BuildQueueView(context.Background(), previous)

		assertQueueViewShape(t, view)
		if previous.Banner != "poll failed" || strings.Contains(previous.SnapshotHTML, "disk full") {
			t.Fatal("previous view was mutated")
		}
		if view.Banner != "Failed to load printers: disk full" || view.TableAbsent || !view.SmartQueueOn || !view.Divider {
			t.Fatalf("view = %+v, want the load error with the previous table", view)
		}
		if len(view.Rows) != 2 || view.Rows[0] != previous.Rows[0] || view.Rows[1] != previous.Rows[1] {
			t.Fatalf("rows = %+v, want the previous rows", view.Rows)
		}
		if strings.Contains(view.SnapshotHTML, "stale-snapshot") || strings.Contains(view.SnapshotHTML, "poll failed") {
			t.Fatalf("snapshot kept the old banner:\n%s", view.SnapshotHTML)
		}
		keepAt := strings.Index(view.SnapshotHTML, `id="job-keep-me"`)
		dividerAt := strings.Index(view.SnapshotHTML, ">Low priority<")
		lowAt := strings.Index(view.SnapshotHTML, `id="job-low-keep"`)
		if keepAt < 0 || dividerAt < 0 || lowAt < 0 || keepAt >= dividerAt || dividerAt >= lowAt {
			t.Fatalf("previous rows were not kept in order:\n%s", view.SnapshotHTML)
		}
		assertViewCalls(t, api, "get-jobs", "get-printers")
	})

	t.Run("load error replaces empty previous", func(t *testing.T) {
		api := &viewClient{jobsErr: errors.New("disk full")}
		srv := newViewServer(t, api, nil)
		previous := &QueueView{
			TableAbsent:  true,
			SnapshotHTML: `<div id="queue-live"><p class="empty">No pending print jobs.</p></div>`,
		}

		view := srv.BuildQueueView(context.Background(), previous)

		assertQueueViewShape(t, view)
		if view.Banner != "Failed to load print jobs: disk full" || !view.TableAbsent || len(view.Rows) != 0 {
			t.Fatalf("view = %+v, want the load error and no table", view)
		}
		if strings.Contains(view.SnapshotHTML, "No pending print jobs.") {
			t.Fatalf("empty copy stayed beside the load error:\n%s", view.SnapshotHTML)
		}
	})

	t.Run("only normal jobs omit the divider", func(t *testing.T) {
		api := &viewClient{jobs: []printago.PrintJob{{ID: "mid", PartName: "Mid", Priority: 999}}}
		srv := newViewServer(t, api, &smartqueue.Plan{})

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if view.Divider || len(view.Rows) != 1 || view.Rows[0].Section != "normal" {
			t.Fatalf("view divider = %v rows = %+v, want one normal row", view.Divider, view.Rows)
		}
		if strings.Contains(view.SnapshotHTML, "Low priority") {
			t.Fatalf("divider rendered for a normal job:\n%s", view.SnapshotHTML)
		}
	})

	t.Run("only low jobs include the divider", func(t *testing.T) {
		api := &viewClient{jobs: []printago.PrintJob{{ID: "bottom", PartName: "Bottom", Priority: 1000}}}
		srv := newViewServer(t, api, &smartqueue.Plan{})

		view := srv.BuildQueueView(context.Background(), nil)

		assertQueueViewShape(t, view)
		if !view.Divider || len(view.Rows) != 1 || view.Rows[0].Section != "low" {
			t.Fatalf("view divider = %v rows = %+v, want one low row", view.Divider, view.Rows)
		}
		if strings.Index(view.SnapshotHTML, ">Low priority<") > strings.Index(view.SnapshotHTML, `id="job-bottom"`) {
			t.Fatalf("divider is not before the low row:\n%s", view.SnapshotHTML)
		}
	})
}

func TestBuildQueueViewCollapsesQuantity(t *testing.T) {
	red := "#FF0000FF"
	blue := "#0000FFFF"
	partID := "part-lid"
	otherPart := "part-other"
	parent := "parent-plate"
	lid := func(id, label, variant string) printago.PrintJob {
		return printago.PrintJob{
			ID:       id,
			PartID:   &partID,
			PartName: "Hexagon lid",
			Label:    label,
			Priority: 100,
			MaterialAssignments: printago.MaterialAssignments{
				"0": {{VariantID: variant, MaterialID: "mat-pla"}},
			},
		}
	}
	tagged := lid("job-tag", "9pcs", "var-red")
	tagged.RequiredPrinterTags = map[string]string{"printer.id": "p9"}
	other := lid("job-other-part", "9pcs", "var-red")
	other.PartID = &otherPart
	low := lid("job-low", "9pcs", "var-red")
	low.Priority = 1000
	child := lid("job-child", "9pcs", "var-red")
	child.ParentJobID = &parent

	api := &viewClient{
		jobs: []printago.PrintJob{
			lid("job-a", "9pcs", "var-red"),
			{
				ID: "job-b", PartName: "Hexagon bottom", Label: "bottom", Priority: 100,
				MaterialAssignments: printago.MaterialAssignments{
					"0": {{VariantID: "var-blue", MaterialID: "mat-pla"}},
				},
			},
			lid("job-c", "9pcs", "var-red"),
			low,
			lid("job-d", "9pcs", "var-red"),
			lid("job-e", "other", "var-red"),
			lid("job-f", "9pcs", "var-blue"),
			tagged,
			other,
			child,
		},
		materials: []printago.Material{{ID: "mat-pla", Name: "PLA Basic", Type: "PLA"}},
		variants: []printago.MaterialVariant{
			{ID: "var-red", MaterialID: "mat-pla", Name: "Red", Color: &red},
			{ID: "var-blue", MaterialID: "mat-pla", Name: "Blue", Color: &blue},
		},
	}
	plan := &smartqueue.Plan{Rows: map[string]smartqueue.Row{
		"job-a":          {PrinterID: "p1", PrinterName: "Alpha", Status: smartqueue.StatusAssigned},
		"job-b":          {PrinterID: "p2", PrinterName: "Beta", Status: smartqueue.StatusAssigned},
		"job-c":          {PrinterID: "p3", PrinterName: "Gamma", Status: smartqueue.StatusAssigned},
		"job-d":          {Status: smartqueue.StatusWaiting},
		"job-e":          {PrinterID: "p4", PrinterName: "Delta", Status: smartqueue.StatusAssigned},
		"job-f":          {PrinterID: "p5", PrinterName: "Epsilon", Status: smartqueue.StatusAssigned},
		"job-tag":        {PrinterID: "p9", PrinterName: "Tagged", Status: smartqueue.StatusAssigned},
		"job-other-part": {PrinterID: "p8", PrinterName: "Other", Status: smartqueue.StatusAssigned},
		"job-child":      {Status: smartqueue.StatusMerged},
		"job-low":        {Status: smartqueue.StatusWaiting},
	}}
	srv := newViewServer(t, api, plan)

	view := srv.BuildQueueView(context.Background(), nil)

	assertQueueViewShape(t, view)
	wantIDs := []string{"job-a", "job-b", "job-e", "job-f", "job-tag", "job-other-part", "job-child", "job-low"}
	wantSections := []string{"normal", "normal", "normal", "normal", "normal", "normal", "normal", "low"}
	if len(view.Rows) != len(wantIDs) {
		t.Fatalf("rows = %d, want %d", len(view.Rows), len(wantIDs))
	}
	for i, row := range view.Rows {
		if row.ID != wantIDs[i] || row.Section != wantSections[i] {
			t.Fatalf("row %d = %s/%s, want %s/%s", i, row.ID, row.Section, wantIDs[i], wantSections[i])
		}
	}
	group := rowByID(t, view, "job-a").HTML
	if !strings.Contains(group, ">x3<") || strings.Contains(group, ">x1<") {
		t.Fatalf("quantity badge missing:\n%s", group)
	}
	if !strings.Contains(group, `class="assignment-list"`) {
		t.Fatalf("assignment list missing:\n%s", group)
	}
	alpha := strings.Index(group, ">Alpha<")
	gamma := strings.Index(group, ">Gamma<")
	if alpha < 0 || gamma < alpha {
		t.Fatalf("assigned printers = %q, want Alpha then Gamma", group)
	}
	if !strings.Contains(group, "1 × Waiting for a printer") || !strings.Contains(group, `value="job-c"`) || !strings.Contains(group, `value="job-d"`) {
		t.Fatalf("collapsed copies missing from the row:\n%s", group)
	}
	if strings.Contains(rowByID(t, view, "job-b").HTML, "assignment-list") || strings.Contains(rowByID(t, view, "job-b").HTML, "job-count") {
		t.Fatalf("single job rendered a quantity badge or printer list:\n%s", rowByID(t, view, "job-b").HTML)
	}
	if !strings.Contains(rowByID(t, view, "job-low").HTML, ">x1<") && strings.Contains(rowByID(t, view, "job-low").HTML, "job-count") {
		t.Fatalf("low copy joined the normal quantity:\n%s", rowByID(t, view, "job-low").HTML)
	}
	if strings.Count(view.SnapshotHTML, ">Hexagon lid<") != 7 {
		t.Fatalf("lid rows = %d, want the quantity group plus the distinct jobs", strings.Count(view.SnapshotHTML, ">Hexagon lid<"))
	}
}

func assertQueueViewShape(t *testing.T, view *QueueView) {
	t.Helper()
	if view == nil {
		t.Fatal("view = nil")
	}
	html := view.SnapshotHTML
	if !strings.HasPrefix(html, `<div id="queue-live">`) || !strings.HasSuffix(html, "</div>") {
		t.Fatalf("snapshot is not the outer #queue-live element:\n%s", html)
	}
	if strings.Contains(html, "half-life-input") || strings.Contains(html, "last-refresh") || strings.Contains(html, "location.reload") {
		t.Fatalf("snapshot includes page chrome that stays outside #queue-live:\n%s", html)
	}
	hasTable := strings.Contains(html, "<table>")
	if view.TableAbsent == hasTable {
		t.Fatalf("TableAbsent = %v, table present = %v\n%s", view.TableAbsent, hasTable, html)
	}
	hasDivider := strings.Contains(html, ">Low priority<")
	if view.Divider != hasDivider {
		t.Fatalf("Divider = %v, html divider = %v\n%s", view.Divider, hasDivider, html)
	}
	hasError := strings.Contains(html, `<div class="error">`)
	if (view.Banner == "") == hasError {
		t.Fatalf("Banner = %q, error element present = %v\n%s", view.Banner, hasError, html)
	}
	if view.Banner != "" && !strings.Contains(errorBanner(t, html), view.Banner) {
		t.Fatalf("banner element = %q, want %q", errorBanner(t, html), view.Banner)
	}
	if view.SmartQueueOn {
		assertSmartQueueToggle(t, html, "Smart queue: On", "off", confirmTurnOff)
	} else {
		assertSmartQueueToggle(t, html, "Smart queue: Off", "on", confirmTurnOn)
	}
	for _, row := range view.Rows {
		if row.Section != "normal" && row.Section != "low" {
			t.Fatalf("row %s section = %q", row.ID, row.Section)
		}
		open := `<tr id="job-` + row.ID + `">`
		if !strings.HasPrefix(row.HTML, open) || !strings.HasSuffix(row.HTML, "</tr>") {
			t.Fatalf("row %s HTML is not the outer tr: %s", row.ID, row.HTML)
		}
		if !strings.Contains(html, row.HTML) {
			t.Fatalf("snapshot missing row %s HTML:\n%s", row.ID, html)
		}
	}
	if view.TableAbsent && strings.Contains(html, `<tr id="job-`) {
		t.Fatalf("table is absent but a job row is present:\n%s", html)
	}
}

func assertViewCalls(t *testing.T, api *viewClient, want ...string) {
	t.Helper()
	got := api.callList()
	if !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func rowByID(t *testing.T, view *QueueView, id string) QueueRow {
	t.Helper()
	for _, row := range view.Rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("row %s missing", id)
	return QueueRow{}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func newViewServer(t *testing.T, api *viewClient, plan *smartqueue.Plan) *Server {
	t.Helper()
	return newSwitchServer(t, api, &stubScheduler{plan: plan})
}

func richViewClient() *viewClient {
	color := "#CC0000FF"
	partID := "part-1"
	parent := "parent-plate"
	variantID := "var-crimson"
	return &viewClient{
		jobs: []printago.PrintJob{
			{ID: "low-a", PartName: "Filler", Priority: 1000},
			{
				ID:       "normal-b",
				PartName: "Widget",
				Label:    "Plate 1",
				Priority: 100,
				MaterialAssignments: printago.MaterialAssignments{
					"0": {{VariantID: "var-crimson", MaterialID: "mat-pla"}},
				},
			},
			{ID: "normal-c", PartName: "Other", Priority: 0},
			{ID: "parented", PartName: "Child", Priority: 50, ParentJobID: &parent},
			{ID: "from-part", PartName: "From part", Priority: 40, PartID: &partID},
		},
		printers: []printago.Printer{
			{ID: "p-zulu", Name: "Zulu"},
			{ID: "p-alpha", Name: "Alpha"},
		},
		slots: []printago.PrinterSlot{{
			ID:        "slot-1",
			PrinterID: "p-alpha",
			VariantID: &variantID,
		}},
		materials: []printago.Material{{
			ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{
			ID: "var-crimson", MaterialID: "mat-pla", Name: "Crimson", Color: &color,
		}},
		partAssignments: []printago.PartMaterialAssignment{{
			ID: "a1", PartID: "part-1", MaterialID: "mat-pla", VariantID: "var-crimson", Index: 0,
		}},
	}
}

// viewClient is a Printago client that serves one queue fixture and can fail a read.
type viewClient struct {
	mu              sync.Mutex
	calls           []string
	settings        printago.StoreSettings
	jobs            []printago.PrintJob
	printers        []printago.Printer
	slots           []printago.PrinterSlot
	materials       []printago.Material
	variants        []printago.MaterialVariant
	partAssignments []printago.PartMaterialAssignment
	activeJobs      []printago.PrintJob
	telemetry       map[string]printago.PrintTelemetry
	// telemetryREST counts an HTTP telemetry fetch. GetPrintJobTelemetry is the cache read and leaves this at 0.
	telemetryREST int
	jobsErr       error
	activeJobsErr error
	printersErr   error
	slotsErr      error
	materialsErr  error
	variantsErr   error
	partErr       error
	// groupResult is returned when groupScript is empty.
	groupResult  printago.GroupMatchingResult
	groupErr     error
	groupScript  []printago.GroupMatchingResult
	troubleByID  map[string]printago.MatchingTroubleshootResult
	troubleErr   error
	readyErr     error
	readyCalls   []printerReadyCall
	pauseErr     error
	resumeErr    error
	cancelErr    error
	pauseCalls   []jobPostCall
	resumeCalls  []jobPostCall
	cancelCalls  []jobPostCall
	commandErr   error
	lightErr     error
	commandCalls []printerCommandCall
	lightCalls   []chamberLightCall
	onJobs       func(context.Context)
	onActive     func(context.Context)
}

// jobPostCall is one pause, resume, or cancel invocation.
// limit is the remaining deadline when the call started.
type jobPostCall struct {
	id      string
	limit   time.Duration
	limited bool
}

// printerCommandCall is one SendPrinterCommand invocation.
type printerCommandCall struct {
	id      string
	command string
	limit   time.Duration
	limited bool
}

// chamberLightCall is one SetChamberLight invocation.
type chamberLightCall struct {
	id      string
	on      bool
	limit   time.Duration
	limited bool
}

// printerReadyCall is one ConfirmPrinterReady invocation.
// limit is the remaining deadline when the call started.
type printerReadyCall struct {
	id      string
	ready   bool
	limit   time.Duration
	limited bool
}

func (c *viewClient) callList() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.calls))
	copy(out, c.calls)
	return out
}

func (c *viewClient) record(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, name)
}

func (c *viewClient) GetPrinters(context.Context) ([]printago.Printer, error) {
	c.record("get-printers")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.printersErr != nil {
		return nil, c.printersErr
	}
	return append([]printago.Printer(nil), c.printers...), nil
}

func (c *viewClient) GetPrinterSlots(context.Context) ([]printago.PrinterSlot, error) {
	c.record("get-slots")
	if c.slotsErr != nil {
		return nil, c.slotsErr
	}
	return c.slots, nil
}

func (c *viewClient) GetMaterials(context.Context) ([]printago.Material, error) {
	c.record("get-materials")
	if c.materialsErr != nil {
		return nil, c.materialsErr
	}
	return c.materials, nil
}

func (c *viewClient) GetMaterialVariants(context.Context) ([]printago.MaterialVariant, error) {
	c.record("get-variants")
	if c.variantsErr != nil {
		return nil, c.variantsErr
	}
	return c.variants, nil
}

func (c *viewClient) UpdatePrinterTags(context.Context, string, []string) error {
	c.record("update-printer-tags")
	return nil
}

func (c *viewClient) ConfirmPrinterReady(ctx context.Context, id string, ready bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "confirm-printer-ready")
	call := printerReadyCall{id: id, ready: ready}
	if deadline, ok := ctx.Deadline(); ok {
		call.limit = time.Until(deadline)
		call.limited = true
	}
	c.readyCalls = append(c.readyCalls, call)
	if c.readyErr != nil {
		return c.readyErr
	}
	for i := range c.printers {
		if c.printers[i].ID == id {
			c.printers[i].ConfirmedReady = ready
		}
	}
	return nil
}

func (c *viewClient) readyCallList() []printerReadyCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]printerReadyCall, len(c.readyCalls))
	copy(out, c.readyCalls)
	return out
}

func (c *viewClient) setJobsHook(fn func(context.Context)) {
	c.mu.Lock()
	c.onJobs = fn
	c.mu.Unlock()
}

func (c *viewClient) setActiveHook(fn func(context.Context)) {
	c.mu.Lock()
	c.onActive = fn
	c.mu.Unlock()
}

func (c *viewClient) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.record("get-jobs")
	c.mu.Lock()
	hook := c.onJobs
	c.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	if c.jobsErr != nil {
		return nil, c.jobsErr
	}
	return c.jobs, nil
}

func (c *viewClient) GetPrintJob(context.Context, string) (printago.PrintJob, error) {
	return printago.PrintJob{}, nil
}

func (c *viewClient) GetPrintJobsByStatus(context.Context, string) ([]printago.PrintJob, error) {
	return nil, nil
}

func (c *viewClient) GetActivePrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.record("get-active-jobs")
	c.mu.Lock()
	hook := c.onActive
	c.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	if c.activeJobsErr != nil {
		return c.activeJobs, c.activeJobsErr
	}
	return c.activeJobs, nil
}

// GetPrintJobTelemetry is the cache read. It returns the sample the test stored
// and does not increment telemetryREST.
func (c *viewClient) GetPrintJobTelemetry(_ context.Context, id string) (printago.PrintTelemetry, error) {
	c.record("get-telemetry")
	if c.telemetry == nil {
		return printago.PrintTelemetry{}, nil
	}
	return c.telemetry[id], nil
}

func (c *viewClient) GetPartMaterialAssignments(context.Context, string) ([]printago.PartMaterialAssignment, error) {
	c.record("get-part-assignments")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.partErr != nil {
		return nil, c.partErr
	}
	return c.partAssignments, nil
}

func (c *viewClient) CancelPrintJob(ctx context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteJobPost(ctx, "cancel", id, &c.cancelCalls)
	if c.cancelErr != nil {
		return c.cancelErr
	}
	return nil
}

func (c *viewClient) PausePrintJob(ctx context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteJobPost(ctx, "pause-job", id, &c.pauseCalls)
	if c.pauseErr != nil {
		return c.pauseErr
	}
	for i := range c.activeJobs {
		if c.activeJobs[i].ID == id {
			c.activeJobs[i].Status = "paused"
		}
	}
	return nil
}

func (c *viewClient) ResumePrintJob(ctx context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteJobPost(ctx, "resume-job", id, &c.resumeCalls)
	if c.resumeErr != nil {
		return c.resumeErr
	}
	return nil
}

func (c *viewClient) SendPrinterCommand(ctx context.Context, id, command string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "printer-command")
	call := printerCommandCall{id: id, command: command}
	if deadline, ok := ctx.Deadline(); ok {
		call.limit = time.Until(deadline)
		call.limited = true
	}
	c.commandCalls = append(c.commandCalls, call)
	return c.commandErr
}

func (c *viewClient) SetChamberLight(ctx context.Context, id string, on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "chamber-light")
	call := chamberLightCall{id: id, on: on}
	if deadline, ok := ctx.Deadline(); ok {
		call.limit = time.Until(deadline)
		call.limited = true
	}
	c.lightCalls = append(c.lightCalls, call)
	return c.lightErr
}

func (c *viewClient) commandCallList() []printerCommandCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]printerCommandCall(nil), c.commandCalls...)
}

func (c *viewClient) lightCallList() []chamberLightCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]chamberLightCall(nil), c.lightCalls...)
}

func (c *viewClient) noteJobPost(ctx context.Context, name, id string, dst *[]jobPostCall) {
	c.calls = append(c.calls, name)
	call := jobPostCall{id: id}
	if deadline, ok := ctx.Deadline(); ok {
		call.limit = time.Until(deadline)
		call.limited = true
	}
	*dst = append(*dst, call)
}

func (c *viewClient) pauseCallList() []jobPostCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]jobPostCall(nil), c.pauseCalls...)
}

func (c *viewClient) resumeCallList() []jobPostCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]jobPostCall(nil), c.resumeCalls...)
}

func (c *viewClient) cancelCallList() []jobPostCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]jobPostCall(nil), c.cancelCalls...)
}

func (c *viewClient) PrioritizePrintJob(context.Context, string) error {
	c.record("prioritize")
	return nil
}

func (c *viewClient) UpdatePrintJobTags(context.Context, string, map[string]string) error {
	c.record("update-tags")
	return nil
}

func (c *viewClient) SetPrintJobUserTags(context.Context, []string, []string, []string) error {
	return nil
}

func (c *viewClient) LowPriorityEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.ProcessLowPriorityJobs
}

func (c *viewClient) GetStoreSettings(context.Context) (printago.StoreSettings, error) {
	c.record("get-settings")
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings, nil
}

func (c *viewClient) UpdateStoreSettings(context.Context, printago.StoreSettingsUpdate) error {
	c.record("patch-settings")
	return nil
}

func (c *viewClient) GroupMatching(_ context.Context, _ []string) (printago.GroupMatchingResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "group-matching")
	if len(c.groupScript) > 0 {
		result := c.groupScript[0]
		c.groupScript = c.groupScript[1:]
		return result, nil
	}
	return c.groupResult, c.groupErr
}

func (c *viewClient) MatchingTroubleshoot(_ context.Context, id string) (printago.MatchingTroubleshootResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "troubleshoot")
	if c.troubleErr != nil {
		return printago.MatchingTroubleshootResult{}, c.troubleErr
	}
	if c.troubleByID == nil {
		return printago.MatchingTroubleshootResult{}, nil
	}
	return c.troubleByID[id], nil
}

func (c *viewClient) RunQueue(context.Context) error {
	c.record("run-queue")
	return nil
}

func TestQueueDistinctParts(t *testing.T) {
	api := richViewClient()
	part := "one"
	for i := range api.jobs {
		api.jobs[i].PartID = &part
	}
	srv := newViewServer(t, api, &smartqueue.Plan{})
	srv.BuildQueueView(t.Context(), nil)
	assertViewCalls(t, api, "get-jobs", "get-printers", "get-slots", "get-materials", "get-variants", "get-part-assignments")
}

func TestAssignmentArrivalRefreshesBothViews(t *testing.T) {
	api := richViewClient()
	job := api.jobs[4]
	job.Status = "pending"
	api.jobs = []printago.PrintJob{job}
	api.printers[0].IsOnline = true
	api.activeJobs = []printago.PrintJob{{ID: "active", Status: "printing", AssignedPrinterID: &api.printers[0].ID, PartID: job.PartID}}
	api.partErr = errors.New("temporarily unavailable")
	store := printago.NewStore(api)
	ctx := t.Context()
	store.Connected(ctx)
	hub := NewHub(newSwitchServer(t, store, &stubScheduler{plan: &smartqueue.Plan{}}))
	store.SetOnChange(func() { hub.Refresh(ctx) })
	hub.Refresh(ctx)
	check := func(want bool) {
		t.Helper()
		for page, html := range map[string]string{"queue": rowByID(t, hub.view, job.ID).HTML, "printers": hub.printers.HTML} {
			if strings.Contains(html, "Crimson") != want {
				t.Fatalf("%s Crimson want %v: %s", page, want, html)
			}
		}
	}
	check(false)
	api.partErr = nil
	if _, err := store.GetPartMaterialAssignments(ctx, *job.PartID); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestSharedPresentationRevision(t *testing.T) {
	api := richViewClient()
	api.jobs = api.jobs[1:2]
	api.jobs[0].Status = "pending"
	api.printers[1].IsOnline = true
	store := &trafficStore{Store: printago.NewStore(api)}
	store.Connected(t.Context())
	plan := &smartqueue.Plan{Enabled: true, Revision: store.Store.Snapshot().Revision, Rows: map[string]smartqueue.Row{
		"normal-b": {Status: smartqueue.StatusAssigned, PrinterID: "p-alpha", PrinterName: "Old name", Order: 7},
	}}
	srv := newSwitchServer(t, store, &stubScheduler{plan: plan})
	hub := NewHub(srv)
	for _, current := range []bool{true, false} {
		if !current {
			plan.Revision--
		}
		store.calls = 0
		hub.Refresh(t.Context())
		if store.calls != 1 {
			t.Errorf("live refresh read %d snapshots", store.calls)
		}
		for page, html := range map[string]string{
			"queue":         srv.BuildQueueView(t.Context(), nil).SnapshotHTML,
			"live queue":    hub.view.SnapshotHTML,
			"printers":      srv.BuildPrintersView(t.Context()).HTML,
			"live printers": hub.printers.HTML,
		} {
			if strings.Contains(html, "Old name") || strings.Contains(html, `id="assignment-order-`) != current || current && (!strings.Contains(html, "Alpha") || !strings.Contains(html, ">7</span>")) {
				t.Errorf("%s wrong assignment for current=%v", page, current)
			}
		}
	}
}

func TestAssignmentArrivalForNewJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := richViewClient()
		api.jobs = nil
		api.printers[0].IsOnline = true
		store := printago.NewStore(api)
		ctx := t.Context()
		go store.Run(ctx)
		store.Connected(ctx)
		hub := NewHub(newSwitchServer(t, store, &stubScheduler{plan: &smartqueue.Plan{}}))
		store.SetOnChange(func() { hub.Refresh(ctx) })
		if err := store.Apply("stores/store-1/entities/print_jobs", []byte(`{
			"action":"INSERT","entityType":"print_jobs","entities":{
				"pending":{"id":"pending","status":"pending","partId":"part-1","partName":"Box","priority":0,"requiredPrinterTags":{},"queueOrder":1,"createdAt":"2026-01-01T00:00:00Z","hidden":false},
				"active":{"id":"active","status":"printing","partId":"part-1","partName":"Box","priority":0,"requiredPrinterTags":{},"queueOrder":2,"createdAt":"2026-01-01T00:00:00Z","hidden":false,"assignedPrinterId":"p-zulu"}
			}}`)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(store.PartMaterialAssignments()) != 1 {
			t.Fatal("new jobs did not load their shared part before any page request")
		}
		for page, html := range map[string]string{"queue": rowByID(t, hub.view, "pending").HTML, "printers": hub.printers.HTML} {
			if !strings.Contains(html, "Crimson") {
				t.Errorf("%s missing assignment", page)
			}
		}
		if strings.Count(strings.Join(api.callList(), ","), "get-part-assignments") != 1 {
			t.Fatalf("expected one shared part read, got %v", api.callList())
		}
	})
}

func TestAssignmentArrivalRetriesNewRESTPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := richViewClient()
		job := api.jobs[4]
		job.Status = "pending"
		api.jobs = nil
		api.partErr = errors.New("temporary")
		store := printago.NewStore(api)
		ctx := t.Context()
		go store.Run(ctx)
		store.Connected(ctx)
		api.jobs = []printago.PrintJob{job}
		store.RefreshPrintJobs(ctx)
		synctest.Wait()
		if strings.Count(strings.Join(api.callList(), ","), "get-part-assignments") != 1 {
			t.Fatalf("expected one failed read, got %v", api.callList())
		}
		api.mu.Lock()
		api.partErr = nil
		api.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		if len(store.PartMaterialAssignments()) != 1 {
			t.Fatal("failed demand did not retry")
		}
	})
}

func TestGroupedSetupPresentation(t *testing.T) {
	api := richViewClient()
	job := api.jobs[1]
	job.Status = "pending"
	thumb := "/widget.svg"
	job.ThumbnailURI = &thumb
	job.RequiredPrinterTags = map[string]string{"user.tags": "&=build_plate_smooth"}
	api.jobs = nil
	for _, id := range []string{"one", "two", "three", "four", "five", "other-plate", "other-priority"} {
		job.ID = id
		api.jobs = append(api.jobs, job)
	}
	api.jobs[5].RequiredPrinterTags = map[string]string{"build_plate_generic_black_gold": "1"}
	api.jobs[5].ThumbnailURI = nil
	api.jobs[6].Priority = 200
	for i := range api.printers {
		api.printers[i].IsOnline = true
	}
	store := printago.NewStore(api)
	store.Connected(t.Context())
	plan := &smartqueue.Plan{Revision: store.Snapshot().Revision, Rows: map[string]smartqueue.Row{
		"one":   {Status: smartqueue.StatusAssigned, PrinterID: "p-alpha", PrinterName: "Old name", Order: 2},
		"two":   {Status: smartqueue.StatusAssigned, PrinterID: "p-zulu", Order: 1},
		"three": {Status: smartqueue.StatusWaiting},
		"four":  {Status: smartqueue.StatusWaiting},
		"five":  {Status: smartqueue.StatusWaiting},
	}}
	srv := newSwitchServer(t, store, &stubScheduler{plan: plan})
	for _, on := range []bool{false, true, false} {
		plan.Enabled = on
		queue, printers := renderQueue(t, srv), renderPrinters(t, srv)
		header := "Preview"
		if on {
			header = "Assignment"
		}
		if !strings.Contains(queue, "<th>"+header+"</th>") || strings.Contains(queue, "<th>Filament Matches</th>") == on || !strings.Contains(printers, `class="next-label">Next</div>`) {
			t.Errorf("wrong mode on=%v", on)
		}
		for _, page := range []string{queue, printers} {
			for _, want := range []string{"Widget", thumb, "Crimson", "Alpha", ">2</span>", ">1</span>", `data-job-id="one"`, `data-job-id="two"`} {
				if !strings.Contains(page, want) {
					t.Errorf("missing %s", want)
				}
			}
			if strings.Contains(page, "Old name") {
				t.Error("stale printer")
			}
		}
		if strings.Count(printers, `<span class="plate-label">Smooth</span>`) != 4 {
			t.Error("missing friendly plate on cards or panels")
		}
		for _, hidden := range []string{"Priority ", "Required plate", "build_plate_", ">one<", ">two<", ">Preview<"} {
			if strings.Contains(printers, hidden) {
				t.Errorf("unexpected printer text %q", hidden)
			}
		}
		for _, hidden := range []string{"Priority ", "Required plate", "build_plate_", ">other-priority<"} {
			if strings.Contains(queue, hidden) {
				t.Errorf("unexpected queue text %q", hidden)
			}
		}
		if strings.Count(queue, `<span class="plate-label">Smooth</span>`) != 2 {
			t.Error("expected separate plate labels for groups with different priorities")
		}
		for _, want := range []string{`<span class="plate-label">Generic black/gold</span>`, ">x5<", "3 × Waiting for a printer"} {
			if !strings.Contains(queue, want) {
				t.Errorf("missing %s", want)
			}
		}
		for _, job := range api.jobs {
			if strings.Count(queue, `name="id" value="`+job.ID+`"`) != 2 {
				t.Errorf("missing actions for %s", job.ID)
			}
		}
	}
	plan.Rows["five"] = smartqueue.Row{Status: smartqueue.StatusIncompatible}
	group := renderQueue(t, srv)
	if !strings.Contains(group, "2 × Waiting for a printer") || !strings.Contains(group, "1 × No compatible printer") {
		t.Fatal("lost mixed statuses")
	}
}

func TestGroupReservedCopies(t *testing.T) {
	api := richViewClient()
	job := api.jobs[1]
	api.jobs = nil
	for _, id := range []string{"a", "b", "c"} {
		job.ID = id
		job.RequiredPrinterTags = map[string]string{"printer.id": id, "user.tags": "&=build_plate_smooth"}
		api.jobs = append(api.jobs, job)
	}
	api.jobs[2].RequiredPrinterTags = map[string]string{"user.tags": "&=build_plate_smooth|buddy-hold"}
	srv := newViewServer(t, api, &smartqueue.Plan{Enabled: true})
	view := srv.BuildQueueView(t.Context(), nil)
	if len(view.Rows) != 1 || !strings.Contains(view.Rows[0].HTML, "3 × Calculating…") {
		t.Fatal("reservations split identical jobs")
	}
}
