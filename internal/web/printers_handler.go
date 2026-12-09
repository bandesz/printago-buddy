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
)

type printersPageData struct {
	Page         string
	DataStatus   string
	PrintersLive template.HTML
}

type printersLiveData struct {
	Banner   string
	Printers []printago.Printer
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

// BuildPrintersView reads printers and returns the live fragment.
func (s *Server) BuildPrintersView(ctx context.Context) printersView {
	printers, err := s.client.GetPrinters(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printers", "error", err)
		return printersView{HTML: s.renderPrintersTemplate("printers-live", printersLiveData{
			Banner: "Failed to load printers: " + err.Error(),
		})}
	}

	slices.SortFunc(printers, func(a, b printago.Printer) int {
		if name := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); name != 0 {
			return name
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return printersView{HTML: s.renderPrintersTemplate("printers-live", printersLiveData{
		Printers: printers,
	})}
}

func (s *Server) renderPrintersTemplate(name string, data any) string {
	var buf bytes.Buffer
	if err := s.printersTmpl.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("web: template render error", "template", name, "error", err)
		return ""
	}
	return strings.TrimSpace(buf.String())
}
