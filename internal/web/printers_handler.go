package web

import (
	"bytes"
	"cmp"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type printersPageData struct {
	Page         string
	DataStatus   string
	PrintersLive template.HTML
}

type printersLiveData struct {
	Banner   string
	Printers []printerCard
}

// printerCard is one floor block. running, ready, unmatched, and offline
// render their blocks. Any other status renders the name only.
type printerCard struct {
	ID           string
	Name         string
	Status       string
	ReadyChecked bool
	Thumbnail    string
	Materials    []JobMaterial
	Progress     string
	TimeLeft     string
}

type printersView struct {
	HTML string
}

func (s *Server) handlePrinters(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	view := s.BuildPrintersView(ctx)
	s.render(w, s.printersTmpl, printersPageData{
		Page:         "printers",
		DataStatus:   s.dataStatusText(),
		PrintersLive: renderedHTML(view.HTML),
	})
}

// BuildPrintersView reads the store and returns the live fragment.
// It stops at the first collection error. GetPrintJobTelemetry is the cache read.
func (s *Server) BuildPrintersView(ctx context.Context) printersView {
	printers, err := s.client.GetPrinters(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printers", "error", err)
		return s.printersBanner("Failed to load printers: " + err.Error())
	}
	if _, err = s.client.GetPrinterSlots(ctx); err != nil {
		slog.Error("web: failed to fetch printer slots", "error", err)
		return s.printersBanner("Failed to load printer slots: " + err.Error())
	}
	materials, err := s.client.GetMaterials(ctx)
	if err != nil {
		slog.Error("web: failed to fetch materials", "error", err)
		return s.printersBanner("Failed to load materials: " + err.Error())
	}
	variants, err := s.client.GetMaterialVariants(ctx)
	if err != nil {
		slog.Error("web: failed to fetch material variants", "error", err)
		return s.printersBanner("Failed to load material variants: " + err.Error())
	}
	pending, err := s.client.GetPrintJobs(ctx)
	if err != nil {
		slog.Error("web: failed to fetch print jobs", "error", err)
		return s.printersBanner("Failed to load print jobs: " + err.Error())
	}
	active, err := s.client.GetActivePrintJobs(ctx)
	if err != nil {
		slog.Error("web: failed to fetch active print jobs", "error", err)
		return s.printersBanner("Failed to load print jobs: " + err.Error())
	}

	slices.SortFunc(printers, func(a, b printago.Printer) int {
		if name := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); name != 0 {
			return name
		}
		return cmp.Compare(a.ID, b.ID)
	})

	materialsByID := make(map[string]printago.Material, len(materials))
	for _, material := range materials {
		materialsByID[material.ID] = material
	}
	variantsByID := make(map[string]printago.MaterialVariant, len(variants))
	for _, variant := range variants {
		variantsByID[variant.ID] = variant
	}

	plan := s.currentPlan()
	var nextPlan *smartqueue.Plan
	var banner string
	if plan != nil && plan.Enabled {
		nextPlan = plan
		banner = plan.Err
	}
	nextByPrinter := NextJobs(printers, pending, active, nextPlan, nil)

	cards := make([]printerCard, 0, len(printers))
	for _, printer := range printers {
		var next *printago.PrintJob
		if job, ok := nextByPrinter[printer.ID]; ok {
			next = &job
		}
		cards = append(cards, s.printerCard(ctx, printer, active, next, variantsByID, materialsByID))
	}
	return printersView{HTML: s.renderPrintersTemplate("printers-live", printersLiveData{
		Banner:   banner,
		Printers: cards,
	})}
}

func (s *Server) printersBanner(banner string) printersView {
	return printersView{HTML: s.renderPrintersTemplate("printers-live", printersLiveData{
		Banner: banner,
	})}
}

func (s *Server) printerCard(
	ctx context.Context,
	printer printago.Printer,
	active []printago.PrintJob,
	next *printago.PrintJob,
	variantsByID map[string]printago.MaterialVariant,
	materialsByID map[string]printago.Material,
) printerCard {
	card := printerCard{ID: printer.ID, Name: printer.Name, ReadyChecked: printer.ConfirmedReady}
	current := CurrentJob(printer, active)
	var sample printago.PrintTelemetry
	if current != nil {
		got, err := s.client.GetPrintJobTelemetry(ctx, current.ID)
		if err == nil {
			sample = got
		}
	}
	card.Status = Classify(printer.IsOnline, current, sample.Event, next)
	switch card.Status {
	case "running":
		card.Thumbnail = current.PreviewURI()
		card.Materials = s.jobMaterials(ctx, current, variantsByID, materialsByID)
		if sample.Percent != nil {
			card.Progress = FormatPercent(*sample.Percent)
			if sample.TimeRemaining != nil {
				card.TimeLeft = FormatTimeLeft(*sample.TimeRemaining)
			}
		}
	case "ready":
		card.Thumbnail = next.PreviewURI()
		card.Materials = s.jobMaterials(ctx, next, variantsByID, materialsByID)
	}
	return card
}

func (s *Server) jobMaterials(
	ctx context.Context,
	job *printago.PrintJob,
	variantsByID map[string]printago.MaterialVariant,
	materialsByID map[string]printago.Material,
) []JobMaterial {
	var assignments []printago.PartMaterialAssignment
	if job.PartID != nil {
		rows, err := s.client.GetPartMaterialAssignments(ctx, *job.PartID)
		if err != nil {
			slog.Warn("web: failed to fetch part material assignments", "job", job.ID, "error", err)
		} else {
			assignments = rows
		}
	}
	return JobFilaments(*job, assignments, variantsByID, materialsByID)
}

func (s *Server) renderPrintersTemplate(name string, data any) string {
	var buf bytes.Buffer
	if err := s.printersTmpl.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("web: template render error", "template", name, "error", err)
		return ""
	}
	return strings.TrimSpace(buf.String())
}
