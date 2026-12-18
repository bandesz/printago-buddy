package web

import (
	"bytes"
	"cmp"
	"context"
	"html/template"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

// liveSnapshotData is the fragment template's input. Row HTML is already rendered.
type liveSnapshotData struct {
	Banner       string
	SmartQueueOn bool
	ShowTable    bool
	NormalRows   []template.HTML
	LowRows      []template.HTML
}

// queueJobRowData is one job row. SmartQueueOn hides the best-matching cell.
// Count is how many identical copies this row stands for. AssignedLines lists
// each assigned copy. A single line is the cell text. Several lines are a list.
type queueJobRowData struct {
	Presentation  jobPresentation
	Job           printago.PrintJob
	Count         int
	JobMaterials  []JobMaterial
	Printers      []PrinterCandidate
	Assignment    string
	AssignedLines []AssignmentLine
	SmartQueueOn  bool
}

// AssignmentLine is one assigned copy inside a collapsed queue row.
type AssignmentLine struct {
	JobID string
	Order int
	Name  string
}

// queuedJob is one pending job before identical copies are collapsed.
type queuedJob struct {
	section string
	order   int
	name    string
	data    queueJobRowData
}

type presentation struct {
	printers        []printago.Printer
	slots           []printago.PrinterSlot
	pending, active []printago.PrintJob
	materials       map[string]printago.Material
	variants        map[string]printago.MaterialVariant
	assignments     partLookup
	plan            *smartqueue.Plan
	next            map[string]printago.PrintJob
	observed        uint64
}

type jobPresentation struct {
	ID, Name, Thumbnail string
	Priority, Order     int
	Plates              []string
	Materials           []JobMaterial
}

func (p *presentation) job(job printago.PrintJob, rows []printago.PartMaterialAssignment) jobPresentation {
	_, order := assignedTarget(p.plan, job.ID)
	return jobPresentation{ID: job.ID, Name: panelJobName(&job), Thumbnail: job.PreviewURI(), Priority: job.Priority, Order: order,
		Plates: smartqueue.RequiredPlates(job.RequiredPrinterTags), Materials: JobFilaments(job, rows, p.variants, p.materials)}
}

// Capture one store revision for both pages. Plain REST clients retain the
// ordered reads and error handling of the individual page builders.
func (s *Server) presentation() *presentation {
	source, ok := s.client.(interface{ Snapshot() printago.Snapshot })
	if !ok {
		return nil
	}
	observed := s.readyGen.Load()
	snap := source.Snapshot()
	printers := slices.Collect(maps.Values(snap.Printers))
	sortPrinters(printers)
	parts := make(map[string][]printago.PartMaterialAssignment)
	for _, row := range slices.SortedFunc(maps.Values(snap.Assignments), func(a, b printago.PartMaterialAssignment) int { return cmp.Compare(a.ID, b.ID) }) {
		parts[row.PartID] = append(parts[row.PartID], row)
	}
	lookup := func(job printago.PrintJob) []printago.PartMaterialAssignment {
		if job.PartID == nil {
			return nil
		}
		return parts[*job.PartID]
	}
	var plan *smartqueue.Plan
	var next map[string]printago.PrintJob
	if published := s.currentPlan(); published != nil {
		plan = &smartqueue.Plan{Enabled: published.Enabled, Err: published.Err, Revision: published.Revision}
		if published.Revision == snap.Revision {
			plan.Rows = maps.Clone(published.Rows)
			next = NextJobs(printers, snap.Pending, snap.Active, plan, snap.LowPriority)
			for id, row := range plan.Rows {
				if row.Status != smartqueue.StatusAssigned {
					continue
				}
				if job, ok := next[row.PrinterID]; !ok || job.ID != id {
					delete(plan.Rows, id)
					continue
				}
				row.PrinterName = snap.Printers[row.PrinterID].Name
				plan.Rows[id] = row
			}
		}
	}
	return &presentation{observed: observed, printers: printers, slots: slices.Collect(maps.Values(snap.Slots)), pending: snap.Pending, active: snap.Active,
		materials: snap.Materials, variants: snap.Variants, assignments: lookup, plan: plan, next: next}
}

func (p *presentation) indexMaterials(materials []printago.Material, variants []printago.MaterialVariant) {
	p.materials = make(map[string]printago.Material, len(materials))
	for _, m := range materials {
		p.materials[m.ID] = m
	}
	p.variants = make(map[string]printago.MaterialVariant, len(variants))
	for _, v := range variants {
		p.variants[v.ID] = v
	}
}

// BuildQueueView reads the queue and returns the live fragment.
// A load error keeps previous rows when previous is non-nil.
func (s *Server) BuildQueueView(ctx context.Context, previous *QueueView) *QueueView {
	return s.buildQueueView(ctx, previous, s.presentation())
}

func (s *Server) buildQueueView(ctx context.Context, previous *QueueView, p *presentation) *QueueView {
	if p != nil {
		return s.queueSuccess(p)
	}
	jobs, err := s.client.GetPrintJobs(ctx)
	if err != nil {
		slog.Error("web: failed to fetch print jobs", "error", err)
		return s.queueLoadError(previous, "Failed to load print jobs: "+err.Error())
	}

	printers, err := s.client.GetPrinters(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printers", "error", err)
		return s.queueLoadError(previous, "Failed to load printers: "+err.Error())
	}

	slots, err := s.client.GetPrinterSlots(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printer slots", "error", err)
		return s.queueLoadError(previous, "Failed to load printer slots: "+err.Error())
	}

	materials, err := s.client.GetMaterials(ctx)
	if err != nil {
		slog.Error("web: failed to fetch materials", "error", err)
		return s.queueLoadError(previous, "Failed to load materials: "+err.Error())
	}

	variants, err := s.client.GetMaterialVariants(ctx)
	if err != nil {
		slog.Error("web: failed to fetch material variants", "error", err)
		return s.queueLoadError(previous, "Failed to load material variants: "+err.Error())
	}

	p = &presentation{pending: jobs, printers: printers, slots: slots, assignments: s.partLookup(ctx), plan: s.currentPlan()}
	p.indexMaterials(materials, variants)
	return s.queueSuccess(p)
}

func (s *Server) queueLoadError(previous *QueueView, banner string) *QueueView {
	if previous == nil {
		return s.finishView(liveSnapshotData{
			Banner:       banner,
			SmartQueueOn: s.smartQueueOn(),
		}, nil)
	}
	rows := append([]QueueRow(nil), previous.Rows...)
	return s.finishView(liveSnapshotData{
		Banner:       banner,
		SmartQueueOn: previous.SmartQueueOn,
		ShowTable:    !previous.TableAbsent,
		NormalRows:   rowHTML(rows, "normal"),
		LowRows:      rowHTML(rows, "low"),
	}, rows)
}

func (s *Server) queueSuccess(p *presentation) *QueueView {
	plan, jobs := p.plan, p.pending
	smartOn := plan != nil && plan.Enabled
	var banner string
	if plan != nil {
		banner = plan.Err
	}

	slotsByPrinter := groupSlotsByPrinter(p.slots)
	pending := make([]queuedJob, 0, len(jobs))
	for _, job := range jobs {
		section := "normal"
		if job.Priority == 1000 {
			section = "low"
		}
		jobAssignments := p.assignments(job)
		presented := p.job(job, jobAssignments)
		var ranked []PrinterCandidate
		if !smartOn {
			ranked = RankJobPrinters(job, jobAssignments, p.printers, slotsByPrinter, p.variants, p.materials)
		}
		name, _ := assignedTarget(plan, job.ID)
		pending = append(pending, queuedJob{
			section: section,
			order:   presented.Order,
			name:    name,
			data: queueJobRowData{
				Job:          job,
				Presentation: presented,
				JobMaterials: presented.Materials,
				Printers:     ranked,
				Assignment:   assignmentLabel(plan, job.ID),
				SmartQueueOn: smartOn,
			},
		})
	}
	pending = groupIdenticalJobs(pending)

	normalRows := make([]QueueRow, 0, len(pending))
	var lowRows []QueueRow
	var normal, low []template.HTML
	for _, item := range pending {
		html := s.renderTemplate("queue-job-row", item.data)
		row := QueueRow{ID: item.data.Job.ID, Section: item.section, HTML: html}
		if item.section == "low" {
			lowRows = append(lowRows, row)
			low = append(low, renderedHTML(html))
			continue
		}
		normalRows = append(normalRows, row)
		normal = append(normal, renderedHTML(html))
	}
	rows := make([]QueueRow, 0, len(normalRows)+len(lowRows))
	rows = append(rows, normalRows...)
	rows = append(rows, lowRows...)

	view := s.finishView(liveSnapshotData{
		Banner:       banner,
		SmartQueueOn: smartOn,
		ShowTable:    len(rows) > 0,
		NormalRows:   normal,
		LowRows:      low,
	}, rows)
	view.NextPrinter = NextPrinterAvailable(p.printers, p.active, s.printerStatMap())
	view.NextPrinterKnown = true
	return view
}

func (s *Server) finishView(data liveSnapshotData, rows []QueueRow) *QueueView {
	return &QueueView{
		Banner:       data.Banner,
		SmartQueueOn: data.SmartQueueOn,
		Divider:      data.ShowTable && len(data.LowRows) > 0,
		TableAbsent:  !data.ShowTable,
		SnapshotHTML: s.renderTemplate("queue-live", data),
		Rows:         rows,
	}
}

func (s *Server) smartQueueOn() bool {
	plan := s.currentPlan()
	return plan != nil && plan.Enabled
}

func (s *Server) renderTemplate(name string, data any) string {
	var buf bytes.Buffer
	if err := s.queueTmpl.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("web: template render error", "template", name, "error", err)
		return ""
	}
	return strings.TrimSpace(buf.String())
}

// assignmentNotes collects the assignment lines for one collapsed quantity.
type assignmentNotes struct {
	lines        []AssignmentLine
	seen         map[string]struct{}
	calculating  bool
	waiting      bool
	merged       bool
	unreadable   bool
	incompatible bool
}

// groupIdenticalJobs collapses copies that share a part, label, colors, and
// printer requirements into the earliest row. A merged-plate child stays its
// own row. Normal and low copies stay in their own sections.
func groupIdenticalJobs(jobs []queuedJob) []queuedJob {
	grouped := make([]queuedJob, 0, len(jobs))
	indexByKey := make(map[string]int, len(jobs))
	notes := make([]*assignmentNotes, 0, len(jobs))
	for _, job := range jobs {
		key := job.section + "\x00" + jobIdentity(job.data.Job, job.data.JobMaterials)
		if i, ok := indexByKey[key]; ok {
			grouped[i].data.Count++
			noteAssignment(notes[i], job)
			continue
		}
		job.data.Count = 1
		note := &assignmentNotes{seen: map[string]struct{}{}}
		noteAssignment(note, job)
		indexByKey[key] = len(grouped)
		grouped = append(grouped, job)
		notes = append(notes, note)
	}
	for i := range grouped {
		applyAssignment(&grouped[i].data, notes[i])
	}
	return grouped
}

func jobIdentity(job printago.PrintJob, materials []JobMaterial) string {
	if job.ParentJobID != nil && *job.ParentJobID != "" {
		return "parent\x00" + job.ID
	}
	var b strings.Builder
	b.WriteString(job.PartName)
	b.WriteByte(0)
	b.WriteString(job.Label)
	b.WriteByte(0)
	if job.PartID != nil {
		b.WriteString(*job.PartID)
	}
	if len(job.RequiredPrinterTags) > 0 {
		keys := make([]string, 0, len(job.RequiredPrinterTags))
		for key := range job.RequiredPrinterTags {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			b.WriteByte(0)
			b.WriteString(key)
			b.WriteByte('=')
			b.WriteString(job.RequiredPrinterTags[key])
		}
	}
	for _, line := range materials {
		b.WriteByte(0)
		for _, color := range line.Colors {
			b.WriteString(color.Name)
			b.WriteByte(0)
			b.WriteString(color.Type)
			b.WriteByte(0)
			b.WriteString(string(color.ColorCSS))
			b.WriteByte(0)
		}
	}
	return b.String()
}

func noteAssignment(notes *assignmentNotes, job queuedJob) {
	label := job.data.Assignment
	switch label {
	case "Calculating…":
		notes.calculating = true
	case "Waiting for a printer":
		notes.waiting = true
	case "Part of a merged plate":
		notes.merged = true
	case "Unreadable job age":
		notes.unreadable = true
	case "No compatible printer":
		notes.incompatible = true
	default:
		if label == "" {
			return
		}
		if _, ok := notes.seen[label]; ok {
			return
		}
		notes.seen[label] = struct{}{}
		notes.lines = append(notes.lines, AssignmentLine{
			JobID: job.data.Job.ID,
			Order: job.order,
			Name:  job.name,
		})
	}
}

func applyAssignment(data *queueJobRowData, notes *assignmentNotes) {
	sort.SliceStable(notes.lines, func(i, j int) bool {
		return notes.lines[i].Order < notes.lines[j].Order
	})
	switch {
	case len(notes.lines) > 0:
		data.AssignedLines = notes.lines
		data.Assignment = ""
	case notes.calculating:
		data.Assignment = "Calculating…"
	case notes.waiting:
		data.Assignment = "Waiting for a printer"
	case notes.merged:
		data.Assignment = "Part of a merged plate"
	case notes.unreadable:
		data.Assignment = "Unreadable job age"
	case notes.incompatible:
		data.Assignment = "No compatible printer"
	default:
		data.Assignment = "Calculating…"
	}
}

func rowHTML(rows []QueueRow, section string) []template.HTML {
	var out []template.HTML
	for _, row := range rows {
		if row.Section == section {
			out = append(out, renderedHTML(row.HTML))
		}
	}
	return out
}

// renderedHTML marks template output for insertion into the snapshot.
// html/template already escaped it, and escaping it again would show the tags.
func renderedHTML(s string) template.HTML {
	return template.HTML(s) //nolint:gosec // s is escaped html/template output, or a row that template rendered
}
