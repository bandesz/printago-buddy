package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type queuePageData struct {
	Page        string
	HalfLife    string
	QueueLive   template.HTML
	DataStatus  string
	NextPrinter string
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/printers", http.StatusFound)
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	view := s.BuildQueueView(ctx, nil)
	data := queuePageData{
		Page:        "queue",
		HalfLife:    s.halfLifeText(),
		QueueLive:   template.HTML(applyQueryError(view.SnapshotHTML, r.URL.Query().Get("error"), view.Banner)), //nolint:gosec // query is escaped in applyQueryError; the rest is escaped template output
		DataStatus:  s.dataStatusText(),
		NextPrinter: knownNextPrinter(view.NextPrinter, view.NextPrinterKnown),
	}
	s.render(w, s.queueTmpl, data)
}

// applyQueryError adds a non-empty error query to the first-response fragment.
// BuildQueueView's snapshot stays free of that query. The query is escaped as template text.
func applyQueryError(snapshot, query, banner string) string {
	if query == "" {
		return snapshot
	}
	var b strings.Builder
	for i, msg := range queueBanner(query, &smartqueue.Plan{Err: banner}) {
		if i > 0 {
			b.WriteString("<br>")
		}
		b.WriteString(template.HTMLEscapeString(msg))
	}
	combined := b.String()
	const open = `<div class="error">`
	if i := strings.Index(snapshot, open); i >= 0 {
		rest := snapshot[i+len(open):]
		end := strings.Index(rest, "</div>")
		if end >= 0 {
			return snapshot[:i+len(open)] + combined + rest[end:]
		}
	}
	const live = `<div id="queue-live">`
	if i := strings.Index(snapshot, live); i >= 0 {
		at := i + len(live)
		return snapshot[:at] + `<div class="error">` + combined + `</div>` + snapshot[at:]
	}
	return snapshot
}

func queueBanner(query string, plan *smartqueue.Plan) []string {
	var planErr string
	if plan != nil {
		planErr = plan.Err
	}
	var msgs []string
	if query != "" {
		msgs = append(msgs, query)
	}
	if planErr != "" && planErr != query {
		msgs = append(msgs, planErr)
	}
	return msgs
}

// currentPlan reads the cached plan. A nil scheduler is the same as a plan that has not been published yet.
func (s *Server) currentPlan() *smartqueue.Plan {
	if s.scheduler == nil {
		return nil
	}
	return s.scheduler.Snapshot()
}

func (s *Server) halfLifeText() string {
	if s.scheduler == nil {
		return "1h"
	}
	return s.scheduler.HalfLife()
}

func (s *Server) handleHalfLife(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	raw := r.FormValue("halfLife")
	if s.scheduler == nil {
		redirectQueue(w, r, "Failed to save half-life: smart queue is not running")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.scheduler.SetHalfLife(ctx, raw); err != nil {
		if errors.Is(err, smartqueue.ErrInvalidHalfLife) {
			redirectQueue(w, r, "Invalid half-life: "+raw)
			return
		}
		slog.Error("web: failed to save half-life", "error", err)
		redirectQueue(w, r, "Failed to save half-life: "+err.Error())
		return
	}
	redirectQueue(w, r, "")
}

func (s *Server) handleSmartQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	enabled := r.FormValue("enabled")
	if enabled != "on" && enabled != "off" {
		redirectQueue(w, r, "invalid smart queue value")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var err error
	if enabled == "on" {
		err = s.scheduler.Enable(ctx)
	} else {
		err = s.scheduler.Disable(ctx)
	}
	if err != nil {
		slog.Error("web: failed to update smart queue", "error", err)
		redirectQueue(w, r, "Smart queue update failed: "+err.Error())
		return
	}
	redirectQueue(w, r, "")
}

func inlinePost(r *http.Request) bool {
	return r.Header.Get("X-Buddy-Inline") == "1"
}

func writeInline(w http.ResponseWriter, errorText string) {
	if errorText == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusUnprocessableEntity)
	if _, err := io.WriteString(w, errorText); err != nil { //nolint:gosec // G705: text/plain action error, not HTML
		slog.Error("web: inline response", "error", err)
	}
}

func redirectQueue(w http.ResponseWriter, r *http.Request, errorText string) {
	if inlinePost(r) {
		writeInline(w, errorText)
		return
	}
	loc := "/queue"
	if errorText != "" {
		loc += "?error=" + strings.ReplaceAll(url.QueryEscape(errorText), "+", "%20")
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

func rejectInvalidJobID(w http.ResponseWriter, r *http.Request) {
	const msg = "invalid job id"
	if inlinePost(r) {
		writeInline(w, msg)
		return
	}
	http.Redirect(w, r, "/queue?error="+url.QueryEscape(msg), http.StatusSeeOther)
}

// assignmentLabel is the assignment cell for one visible pending job.
// A nil plan, or a job the plan does not list, is still being calculated.
func assignmentLabel(plan *smartqueue.Plan, jobID string) string {
	if plan == nil {
		return "Calculating…"
	}
	row, ok := plan.Rows[jobID]
	if !ok {
		return "Calculating…"
	}
	switch row.Status {
	case smartqueue.StatusAssigned:
		name := printerLabel(row)
		if row.Order > 0 {
			return fmt.Sprintf("%d \u00b7 %s", row.Order, name)
		}
		return name
	case smartqueue.StatusWaiting:
		return "Waiting for a printer"
	case smartqueue.StatusIncompatible:
		return "No compatible printer"
	case smartqueue.StatusMerged:
		return "Part of a merged plate"
	case smartqueue.StatusUnreadable:
		return "Unreadable job age"
	default:
		return "Calculating…"
	}
}

func printerLabel(row smartqueue.Row) string {
	if row.PrinterName != "" {
		return row.PrinterName
	}
	return row.PrinterID
}

// assignedTarget is the printer name and setup number for an assigned row.
func assignedTarget(plan *smartqueue.Plan, jobID string) (name string, order int) {
	if plan == nil {
		return "", 0
	}
	row, ok := plan.Rows[jobID]
	if !ok || row.Status != smartqueue.StatusAssigned {
		return "", 0
	}
	return printerLabel(row), row.Order
}

// validJobID matches the Printago job ID format: 24 lowercase hex characters.
var validJobID = regexp.MustCompile(`^[a-z0-9]{24}$`)

func (s *Server) handlePrioritizeJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	jobID := r.FormValue("id")
	if !validJobID.MatchString(jobID) {
		rejectInvalidJobID(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.scheduler.Prioritize(ctx, jobID); err != nil {
		slog.Error("web: failed to prioritize print job", "job", jobID, "error", err) //nolint:gosec // jobID is validated against ^[a-z0-9]{24}$ above
		redirectQueue(w, r, "Failed to prioritize job: "+err.Error())
		return
	}
	redirectQueue(w, r, "")
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	jobID := r.FormValue("id")
	if !validJobID.MatchString(jobID) {
		rejectInvalidJobID(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.client.CancelPrintJob(ctx, jobID); err != nil {
		slog.Error("web: failed to cancel print job", "job", jobID, "error", err) //nolint:gosec // jobID is validated against ^[a-z0-9]{24}$ above
		msg := "Failed to cancel job: " + err.Error()
		if inlinePost(r) {
			writeInline(w, msg)
			return
		}
		http.Redirect(w, r, "/queue?error="+url.QueryEscape(msg), http.StatusSeeOther)
		return
	}
	if inlinePost(r) {
		w.WriteHeader(http.StatusNoContent)
	} else {
		http.Redirect(w, r, "/queue", http.StatusSeeOther)
	}
	if s.hub != nil {
		go func() { //nolint:gosec // G118: request context is already done; a child stores a false load error and drops open sockets
			refreshCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.hub.Refresh(refreshCtx)
		}()
	}
}

// groupSlotsByPrinter indexes printer slots by printer ID.
func groupSlotsByPrinter(slots []printago.PrinterSlot) map[string][]printago.PrinterSlot {
	m := make(map[string][]printago.PrinterSlot, len(slots))
	for _, s := range slots {
		m[s.PrinterID] = append(m[s.PrinterID], s)
	}
	return m
}

// fetchAllPartAssignments fetches part material assignments for each job concurrently.
func fetchAllPartAssignments(
	ctx context.Context,
	client printago.ClientInterface,
	jobs []printago.PrintJob,
) map[string][]printago.PartMaterialAssignment {
	type result struct {
		jobID       string
		assignments []printago.PartMaterialAssignment
	}
	ch := make(chan result, len(jobs))
	var wg sync.WaitGroup
	for _, job := range jobs {
		if job.PartID == nil {
			continue
		}
		wg.Add(1)
		go func(j printago.PrintJob) {
			defer wg.Done()
			a, err := client.GetPartMaterialAssignments(ctx, *j.PartID)
			if err != nil {
				slog.Warn("web: failed to fetch part material assignments", "job", j.ID, "error", err)
			}
			ch <- result{j.ID, a}
		}(job)
	}
	wg.Wait()
	close(ch)

	m := make(map[string][]printago.PartMaterialAssignment, len(jobs))
	for r := range ch {
		m[r.jobID] = r.assignments
	}
	return m
}
