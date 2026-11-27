package web

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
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
type queueJobRowData struct {
	Job          printago.PrintJob
	JobMaterials []JobMaterial
	Printers     []PrinterCandidate
	Assignment   string
	SmartQueueOn bool
}

// BuildQueueView reads the queue and returns the live fragment.
// A load error keeps previous rows when previous is non-nil.
func (s *Server) BuildQueueView(ctx context.Context, previous *QueueView) *QueueView {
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

	assignments := fetchAllPartAssignments(ctx, s.client, jobs)
	plan := s.currentPlan()
	return s.queueSuccess(jobs, printers, slots, materials, variants, assignments, plan)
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

func (s *Server) queueSuccess(
	jobs []printago.PrintJob,
	printers []printago.Printer,
	slots []printago.PrinterSlot,
	materials []printago.Material,
	variants []printago.MaterialVariant,
	assignments map[string][]printago.PartMaterialAssignment,
	plan *smartqueue.Plan,
) *QueueView {
	smartOn := plan != nil && plan.Enabled
	var banner string
	if plan != nil {
		banner = plan.Err
	}

	slotsByPrinter := groupSlotsByPrinter(slots)
	materialsByID := make(map[string]printago.Material, len(materials))
	for _, material := range materials {
		materialsByID[material.ID] = material
	}
	variantsByID := make(map[string]printago.MaterialVariant, len(variants))
	for _, variant := range variants {
		variantsByID[variant.ID] = variant
	}

	normalRows := make([]QueueRow, 0, len(jobs))
	var lowRows []QueueRow
	var normal, low []template.HTML
	for _, job := range jobs {
		jobAssignments := assignments[job.ID]
		html := s.renderTemplate("queue-job-row", queueJobRowData{
			Job:          job,
			JobMaterials: JobFilaments(job, jobAssignments, variantsByID, materialsByID),
			Printers:     RankJobPrinters(job, jobAssignments, printers, slotsByPrinter, variantsByID, materialsByID),
			Assignment:   assignmentLabel(plan, job.ID),
			SmartQueueOn: smartOn,
		})
		row := QueueRow{ID: job.ID, Section: "normal", HTML: html}
		if job.Priority == 1000 {
			row.Section = "low"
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

	return s.finishView(liveSnapshotData{
		Banner:       banner,
		SmartQueueOn: smartOn,
		ShowTable:    len(rows) > 0,
		NormalRows:   normal,
		LowRows:      low,
	}, rows)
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
