package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bandesz/printago-buddy/internal/homeassistant"
	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

//go:embed templates
var templateFS embed.FS

// queueScheduler is the smart queue surface the queue page reads and the switch and Prioritize post to.
// *smartqueue.Scheduler implements it.
type queueScheduler interface {
	Snapshot() *smartqueue.Plan
	Enable(ctx context.Context) error
	Disable(ctx context.Context) error
	Prioritize(ctx context.Context, jobID string) error
	HalfLife() string
	SetHalfLife(ctx context.Context, raw string) error
}

// Server serves the Printago Buddy web UI.
type Server struct {
	client       printago.ClientInterface
	scheduler    queueScheduler
	port         int
	queueTmpl    *template.Template
	printersTmpl *template.Template
	hub          *Hub
	dataStatus   func() string
	printerStats func() map[string]realtime.PrinterStat
	articlesMu   sync.Mutex
	lastArticles []printerCard
	articlesSet  bool
	// readyGen advances after each successful confirm. A printers build records
	// the value it observed when it read printers.
	readyGen atomic.Uint64
	// chamberHold is the last successful chamber light per printer, with the
	// printer-stat sequence observed when that post completed. It stays until
	// a later stat reports that same on or off. chamberMu guards the map.
	// SetChamberLight does not run while chamberMu is held.
	chamberMu   sync.Mutex
	chamberHold map[string]chamberLightHold
	// lowMu guards the processLowPriorityJobs cache. The printers page reads
	// the store setting at most once per lowPriorityTTL.
	lowMu    sync.Mutex
	lowAt    time.Time
	lowOn    bool
	lowKnown bool
	// plugs is the Home Assistant session. Nil means the printer page has no plug buttons.
	plugs homeassistant.Plugs
}

// chamberLightHold is one successful chamber post and the stat sequence then stored.
type chamberLightHold struct {
	state    string
	sequence uint64
}

// NewServer parses templates and creates a Server. Returns an error if any
// template fails to parse. scheduler is stored for the queue page.
func NewServer(client printago.ClientInterface, scheduler *smartqueue.Scheduler, port int) (*Server, error) {
	base, err := template.ParseFS(templateFS, "templates/base.html")
	if err != nil {
		return nil, fmt.Errorf("parse base template: %w", err)
	}

	liveJS, err := templateFS.ReadFile("templates/live.js")
	if err != nil {
		return nil, fmt.Errorf("read live script: %w", err)
	}
	queueTmpl, err := parsePageTemplate(base, "templates/queue.html", "queue", string(liveJS))
	if err != nil {
		return nil, err
	}
	printersTmpl, err := parsePageTemplate(base, "templates/printers.html", "printers", string(liveJS))
	if err != nil {
		return nil, err
	}

	var stored queueScheduler
	if scheduler != nil {
		stored = scheduler
	}
	return &Server{
		client:       client,
		scheduler:    stored,
		port:         port,
		queueTmpl:    queueTmpl,
		printersTmpl: printersTmpl,
	}, nil
}

func parsePageTemplate(base *template.Template, file, label, liveJS string) (*template.Template, error) {
	clone, err := base.Clone()
	if err != nil {
		return nil, fmt.Errorf("clone base template: %w", err)
	}
	page, err := clone.ParseFS(templateFS, file)
	if err != nil {
		return nil, fmt.Errorf("parse %s template: %w", label, err)
	}
	if _, err := page.New("live-script").Parse("<script>\n" + liveJS + "\n</script>"); err != nil {
		return nil, fmt.Errorf("parse live script: %w", err)
	}
	return page, nil
}

// SetPrinterStats stores the function the printers page reads for live print
// progress. A nil function leaves progress empty.
func (s *Server) SetPrinterStats(fn func() map[string]realtime.PrinterStat) {
	s.printerStats = fn
}

// SetDataStatus stores the function the queue and printers pages read for #data-status.
// A nil function yields an empty string.
func (s *Server) SetDataStatus(fn func() string) {
	s.dataStatus = fn
}

// SetPlugs stores the Home Assistant plug session. A nil value leaves the printer page without plug buttons.
func (s *Server) SetPlugs(plugs homeassistant.Plugs) {
	s.plugs = plugs
}

func (s *Server) dataStatusText() string {
	if s.dataStatus == nil {
		return ""
	}
	return s.dataStatus()
}

// Start registers routes and blocks serving HTTP on the configured port.
func (s *Server) Start() error {
	return s.StartContext(context.Background())
}

func (s *Server) StartContext(ctx context.Context) error {
	addr := fmt.Sprintf(":%d", s.port)
	slog.Info("web server started", "addr", "http://localhost"+addr)
	srv := &http.Server{
		Addr:         addr,
		Handler:      s.routes(),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	return srv.ListenAndServe()
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/queue", s.handleQueue)
	mux.HandleFunc("/printers", s.handlePrinters)
	mux.HandleFunc("/printers/ready", s.handlePrinterReady)
	mux.HandleFunc("/printers/jobs/pause", s.handlePausePrintJob)
	mux.HandleFunc("/printers/jobs/resume", s.handleResumePrintJob)
	mux.HandleFunc("/printers/jobs/cancel", s.handleCancelPrintFromPanel)
	mux.HandleFunc("/printers/command", s.handlePrinterCommand)
	mux.HandleFunc("/printers/light", s.handlePrinterLight)
	mux.HandleFunc("/printers/power", s.handlePrinterPower)
	mux.HandleFunc("/smart-queue", s.handleSmartQueue)
	mux.HandleFunc("/cancel-job", s.handleCancelJob)
	mux.HandleFunc("/prioritize-job", s.handlePrioritizeJob)
	mux.HandleFunc("/half-life", s.handleHalfLife)
	mux.HandleFunc("/live", s.handleLive)
	return mux
}

func (s *Server) render(w http.ResponseWriter, tmpl *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, "base", data); err != nil {
		slog.Error("web: template render error", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}
