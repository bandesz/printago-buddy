package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bandesz/printago-buddy/internal/homeassistant"
	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type printersPageData struct {
	Page         string
	DataStatus   string
	NextPrinter  string
	PrintersLive template.HTML
}

type printersLiveData struct {
	Banner   string
	Printers []printerCard
	HA       string
	HASet    bool
}

// printerCard is one floor block. running, ready, error, unmatched, and offline
// render their blocks. Any other status renders the name only.
type printerCard struct {
	ID              string
	Name            string
	Status          string
	ReadyChecked    bool
	ChamberOn       bool
	ShowPlaceholder bool
	Thumbnail       string
	Materials       []JobMaterial
	Progress        string
	TimeLeft        string
	Overlay         string
	Badge           string
	JobName         string
	JobID           string
	Temps           []string
	LocalPrint      bool
	Plug            bool
	PlugState       string
}

// readyConfirmKey marks the refresh started by a successful ready post.
// The value is the confirm generation that refresh has to publish.
type readyConfirmKey struct{}

type printersView struct {
	HTML string
	// commit is set when this view may replace the hub's printers view.
	commit bool
	// NextPrinter is the sidebar badge. NextPrinterKnown is false when this
	// build did not read printers and active jobs, so a previous badge stays.
	NextPrinter      string
	NextPrinterKnown bool
}

func (s *Server) handlePrinters(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	view := s.BuildPrintersView(ctx)
	s.render(w, s.printersTmpl, printersPageData{
		Page:         "printers",
		DataStatus:   s.dataStatusText(),
		NextPrinter:  knownNextPrinter(view.NextPrinter, view.NextPrinterKnown),
		PrintersLive: renderedHTML(applyPrintersQueryError(view.HTML, r.URL.Query().Get("error"))),
	})
}

func knownNextPrinter(text string, known bool) string {
	if !known {
		return ""
	}
	return text
}

// applyPrintersQueryError shows a non-empty error query in .error on this response.
// BuildPrintersView stays free of that query. The query is escaped as template text.
func applyPrintersQueryError(snapshot, query string) string {
	if query == "" {
		return snapshot
	}
	escaped := template.HTMLEscapeString(query)
	const open = `<div class="error">`
	if i := strings.Index(snapshot, open); i >= 0 {
		rest := snapshot[i+len(open):]
		end := strings.Index(rest, "</div>")
		if end >= 0 {
			if rest[:end] == "" {
				return snapshot[:i+len(open)] + escaped + rest[end:]
			}
			return snapshot[:i+len(open)] + escaped + "<br>" + rest
		}
	}
	const marker = `id="printers-live"`
	i := strings.Index(snapshot, marker)
	if i < 0 {
		return snapshot
	}
	end := strings.IndexByte(snapshot[i:], '>')
	if end < 0 {
		return snapshot
	}
	at := i + end + 1
	return snapshot[:at] + `<div class="error">` + escaped + `</div>` + snapshot[at:]
}

func (s *Server) handlePrinterReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id := r.FormValue("id")
	if !validJobID.MatchString(id) {
		redirectPrinters(w, r, "invalid printer id")
		return
	}
	var ready bool
	switch r.FormValue("ready") {
	case "on":
		ready = true
	case "off":
		ready = false
	default:
		redirectPrinters(w, r, "invalid ready value")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.client.ConfirmPrinterReady(ctx, id, ready); err != nil {
		slog.Error("web: failed to update printer ready", "printer", id, "error", err) //nolint:gosec // printer id is validated against ^[a-z0-9]{24}$ above
		redirectPrinters(w, r, "Failed to update printer ready: "+err.Error())
		return
	}
	gen := s.readyGen.Add(1)
	redirectPrinters(w, r, "")
	if s.hub != nil {
		go func() { //nolint:gosec // G118: request context is already done; a child stores a false load error and drops open sockets
			refreshCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.hub.Refresh(context.WithValue(refreshCtx, readyConfirmKey{}, gen))
		}()
	}
}

func (s *Server) handlePausePrintJob(w http.ResponseWriter, r *http.Request) {
	s.postPrinterJob(w, r, s.client.PausePrintJob, "Failed to pause print: ", "web: failed to pause print")
}

func (s *Server) handleResumePrintJob(w http.ResponseWriter, r *http.Request) {
	s.postPrinterJob(w, r, s.client.ResumePrintJob, "Failed to resume print: ", "web: failed to resume print")
}

func (s *Server) handleCancelPrintFromPanel(w http.ResponseWriter, r *http.Request) {
	s.postPrinterJob(w, r, s.client.CancelPrintJob, "Failed to cancel print: ", "web: failed to cancel print")
}

func (s *Server) postPrinterJob(w http.ResponseWriter, r *http.Request, act func(context.Context, string) error, failText, logMsg string) {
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
		redirectPrinters(w, r, "invalid job id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := act(ctx, jobID); err != nil {
		slog.Error(logMsg, "job", jobID, "error", err) //nolint:gosec // job id is validated against ^[a-z0-9]{24}$ above
		redirectPrinters(w, r, failText+err.Error())
		return
	}
	redirectPrinters(w, r, "")
	if s.hub != nil {
		go func() { //nolint:gosec // G118: request context is already done; a child stores a false load error and drops open sockets
			refreshCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.hub.Refresh(refreshCtx)
		}()
	}
}

func (s *Server) handlePrinterCommand(w http.ResponseWriter, r *http.Request) {
	id, ok := s.readPrinterPost(w, r)
	if !ok {
		return
	}
	command := r.FormValue("command")
	failText, logMsg, ok := printerCommandFailure(command)
	if !ok {
		redirectPrinters(w, r, "invalid printer command")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	err := s.client.SendPrinterCommand(ctx, id, command)
	s.finishPrinterPost(w, r, id, failText, logMsg, err)
}

func printerCommandFailure(command string) (failText, logMsg string, ok bool) {
	switch command {
	case "pause":
		return "Failed to pause printer: ", "web: failed to pause printer", true
	case "resume":
		return "Failed to resume printer: ", "web: failed to resume printer", true
	case "stop":
		return "Failed to stop printer: ", "web: failed to stop printer", true
	default:
		return "", "", false
	}
}

func (s *Server) handlePrinterLight(w http.ResponseWriter, r *http.Request) {
	id, ok := s.readPrinterPost(w, r)
	if !ok {
		return
	}
	if r.FormValue("light") != "chamber" {
		redirectPrinters(w, r, "invalid light")
		return
	}
	var on bool
	switch r.FormValue("state") {
	case "on":
		on = true
	case "off":
		on = false
	default:
		redirectPrinters(w, r, "invalid light state")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	err := s.client.SetChamberLight(ctx, id, on)
	if err == nil {
		state := "off"
		if on {
			state = "on"
		}
		s.setChamberHold(id, state)
	}
	s.finishPrinterPost(w, r, id, "Failed to set chamber light: ", "web: failed to set chamber light", err)
}

func (s *Server) handlePrinterPower(w http.ResponseWriter, r *http.Request) {
	id, ok := s.readPrinterPost(w, r)
	if !ok {
		return
	}
	var on bool
	switch r.FormValue("state") {
	case "on":
		on = true
	case "off":
		on = false
	default:
		redirectPrinters(w, r, "invalid power state")
		return
	}
	if s.plugs == nil {
		redirectPrinters(w, r, "Home Assistant is not configured")
		return
	}
	printers, err := s.client.GetPrinters(r.Context())
	if err != nil {
		slog.Error("web: failed to set printer power", "printer", id, "error", err) //nolint:gosec // printer id is validated against ^[a-z0-9]{24}$ above
		redirectPrinters(w, r, "Failed to set printer power: "+err.Error())
		return
	}
	var name string
	found := false
	for _, printer := range printers {
		if printer.ID == id {
			name = printer.Name
			found = true
			break
		}
	}
	if !found {
		redirectPrinters(w, r, "Failed to set printer power: printer not found")
		return
	}
	entityID := homeassistant.EntityID(name)
	if entityID == "" {
		redirectPrinters(w, r, "Failed to set printer power: plug not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.plugs.Set(ctx, entityID, on); err != nil {
		slog.Error("web: failed to set printer power", "printer", id, "error", err) //nolint:gosec // printer id is validated against ^[a-z0-9]{24}$ above
		redirectPrinters(w, r, printerPowerError(err))
		return
	}
	redirectPrinters(w, r, "")
	s.refreshPrinters()
}

func printerPowerError(err error) string {
	switch {
	case errors.Is(err, homeassistant.ErrUnreachable):
		return "Home Assistant unreachable"
	case errors.Is(err, homeassistant.ErrNotFound):
		return "Failed to set printer power: plug not found"
	case errors.Is(err, homeassistant.ErrUnavailable):
		return "Failed to set printer power: plug unavailable"
	default:
		return "Failed to set printer power: " + err.Error()
	}
}

func (s *Server) setChamberHold(id, state string) {
	var sequence uint64
	if s.printerStats != nil {
		sequence = s.printerStats()[id].Sequence
	}
	s.chamberMu.Lock()
	defer s.chamberMu.Unlock()
	if s.chamberHold == nil {
		s.chamberHold = map[string]chamberLightHold{}
	}
	s.chamberHold[id] = chamberLightHold{state: state, sequence: sequence}
}

// chamberOn is the chamber checkbox. A hold wins until a later stat reports
// the same on or off. printerStats is read before chamberMu is taken, and a
// sample at or before the hold's sequence does not clear the hold.
func (s *Server) chamberOn(printerID string) bool {
	var sampled realtime.PrinterStat
	if s.printerStats != nil {
		sampled = s.printerStats()[printerID]
	}
	s.chamberMu.Lock()
	defer s.chamberMu.Unlock()
	hold, ok := s.chamberHold[printerID]
	if !ok {
		return sampled.ChamberLight == "on"
	}
	if sampled.Sequence > hold.sequence && sampled.ChamberLight == hold.state {
		delete(s.chamberHold, printerID)
	}
	return hold.state == "on"
}

// readPrinterPost accepts a POST form of at most 1024 bytes with a printer id.
// A rejected post is already written. ok is false in that case.
func (s *Server) readPrinterPost(w http.ResponseWriter, r *http.Request) (id string, ok bool) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return "", false
	}
	id = r.FormValue("id")
	if !validJobID.MatchString(id) {
		redirectPrinters(w, r, "invalid printer id")
		return "", false
	}
	return id, true
}

func (s *Server) finishPrinterPost(w http.ResponseWriter, r *http.Request, id, failText, logMsg string, err error) {
	if err != nil {
		slog.Error(logMsg, "printer", id, "error", err) //nolint:gosec // printer id is validated against ^[a-z0-9]{24}$ above
		redirectPrinters(w, r, failText+err.Error())
		return
	}
	redirectPrinters(w, r, "")
	s.refreshPrinters()
}

func (s *Server) refreshPrinters() {
	if s.hub == nil {
		return
	}
	go func() { //nolint:gosec // G118: request context is already done; a child stores a false load error and drops open sockets
		refreshCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s.hub.Refresh(refreshCtx)
	}()
}

func redirectPrinters(w http.ResponseWriter, r *http.Request, errorText string) {
	if inlinePost(r) {
		writeInline(w, errorText)
		return
	}
	loc := "/printers"
	if errorText != "" {
		loc += "?error=" + strings.ReplaceAll(url.QueryEscape(errorText), "+", "%20")
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

// BuildPrintersView reads the store and returns the live fragment.
// It stops at the first collection error. GetPrintJobTelemetry is the cache read.
// A canceled build does not replace the kept articles. A build that read printers
// before the latest successful confirm does not either. The ready-post refresh
// finishes matching after its deadline once that read saw the posted confirm.
func (s *Server) BuildPrintersView(ctx context.Context) printersView {
	observed := s.readyGen.Load()
	printers, err := s.client.GetPrinters(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printers", "error", err)
		return s.printersReadError(ctx, "Failed to load printers: "+err.Error())
	}
	slots, err := s.client.GetPrinterSlots(ctx)
	if err != nil {
		slog.Error("web: failed to fetch printer slots", "error", err)
		return s.printersReadError(ctx, "Failed to load printer slots: "+err.Error())
	}
	materials, err := s.client.GetMaterials(ctx)
	if err != nil {
		slog.Error("web: failed to fetch materials", "error", err)
		return s.printersReadError(ctx, "Failed to load materials: "+err.Error())
	}
	variants, err := s.client.GetMaterialVariants(ctx)
	if err != nil {
		slog.Error("web: failed to fetch material variants", "error", err)
		return s.printersReadError(ctx, "Failed to load material variants: "+err.Error())
	}
	pending, err := s.client.GetPrintJobs(ctx)
	if err != nil {
		slog.Error("web: failed to fetch print jobs", "error", err)
		if ctx.Err() != nil {
			return printersView{}
		}
		return s.printersJobFailure(ctx, printers, err, observed)
	}
	active, err := s.client.GetActivePrintJobs(ctx)
	if err != nil {
		slog.Error("web: failed to fetch active print jobs", "error", err)
		if ctx.Err() != nil {
			return printersView{}
		}
		return s.printersJobFailure(ctx, printers, err, observed)
	}
	detached := s.readyPostCurrent(ctx, observed)
	if ctx.Err() != nil && !detached {
		return printersView{}
	}

	sortPrinters(printers)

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
	var groups []smartqueue.PlanGroup
	var banner string
	matchCtx := ctx
	if detached {
		matchCtx = context.WithoutCancel(ctx)
	}
	if plan != nil && plan.Enabled {
		nextPlan = plan
		banner = plan.Err
	} else {
		var matchErr error
		groups, matchErr = s.previewGroups(matchCtx, printers, slots, pending, active)
		if matchErr != nil {
			banner = "Failed to match print jobs: " + matchErr.Error()
			groups = nil
		} else if plan != nil {
			banner = plan.Err
		}
	}
	nextByPrinter := NextJobs(printers, pending, active, nextPlan, groups, s.processLowPriority(matchCtx))

	cards := make([]printerCard, 0, len(printers))
	for _, printer := range printers {
		var next *printago.PrintJob
		if job, ok := nextByPrinter[printer.ID]; ok {
			next = &job
		}
		cards = append(cards, s.printerCard(ctx, printer, active, next, variantsByID, materialsByID))
	}
	view := s.renderPrinterCards(banner, cards)
	view.NextPrinter = NextPrinterAvailable(printers, active, s.printerStatMap())
	view.NextPrinterKnown = true
	if !s.keepSnapshot(ctx, observed, detached) {
		return view
	}
	s.storeArticles(cards)
	return commitPrinters(view)
}

// lowPriorityTTL is how long a printers view reuses processLowPriorityJobs.
const lowPriorityTTL = 15 * time.Second

// processLowPriority reports whether the store is running the low-priority queue.
// A failed read keeps the last value. The first failed read leaves the queue on.
func (s *Server) processLowPriority(ctx context.Context) bool {
	s.lowMu.Lock()
	if s.lowKnown && time.Since(s.lowAt) < lowPriorityTTL {
		on := s.lowOn
		s.lowMu.Unlock()
		return on
	}
	s.lowMu.Unlock()

	settings, err := s.client.GetStoreSettings(ctx)
	if err != nil {
		slog.Warn("web: failed to fetch store settings", "error", err)
		s.lowMu.Lock()
		defer s.lowMu.Unlock()
		if s.lowKnown {
			return s.lowOn
		}
		return true
	}
	s.lowMu.Lock()
	defer s.lowMu.Unlock()
	s.lowKnown = true
	s.lowAt = time.Now()
	s.lowOn = settings.ProcessLowPriorityJobs
	return s.lowOn
}

func (s *Server) printersBanner(banner string) printersView {
	return s.renderPrinterCards(banner, nil)
}

func (s *Server) renderPrinterCards(banner string, cards []printerCard) printersView {
	for i := range cards {
		cards[i].ChamberOn = s.chamberOn(cards[i].ID)
	}
	status, haSet := s.applyPlugStates(cards)
	return printersView{HTML: s.renderPrintersTemplate("printers-live", printersLiveData{
		Banner:   banner,
		Printers: cards,
		HA:       status,
		HASet:    haSet,
	})}
}

func (s *Server) applyPlugStates(cards []printerCard) (status string, ok bool) {
	if s.plugs == nil {
		return "", false
	}
	status = s.plugs.Status()
	for i := range cards {
		cards[i].Plug = true
		cards[i].PlugState = "unavailable"
		if status != "up" {
			continue
		}
		switch state := s.plugs.State(homeassistant.EntityID(cards[i].Name)); state {
		case "on", "off":
			cards[i].PlugState = state
		}
	}
	return status, true
}

func (s *Server) printersKeptOrBanner(banner string) printersView {
	if cards, ok := s.storedArticles(); ok {
		return s.renderPrinterCards(banner, cards)
	}
	return s.printersBanner(banner)
}

func (s *Server) printersReadError(ctx context.Context, banner string) printersView {
	if ctx.Err() != nil {
		return printersView{}
	}
	return commitPrinters(s.printersKeptOrBanner(banner))
}

func (s *Server) printersJobFailure(ctx context.Context, printers []printago.Printer, cause error, observed uint64) printersView {
	banner := "Failed to load print jobs: " + cause.Error()
	cards, kept := s.storedArticles()
	if !kept {
		cards = degradedPrinterCards(printers)
		for i := range cards {
			cards[i].Temps = s.heaterLines(cards[i].ID)
		}
	}
	view := s.renderPrinterCards(banner, cards)
	if !s.keepSnapshot(ctx, observed, false) {
		return view
	}
	if !kept {
		s.storeArticles(cards)
	}
	return commitPrinters(view)
}

func (s *Server) readyPostCurrent(ctx context.Context, observed uint64) bool {
	gen, ok := ctx.Value(readyConfirmKey{}).(uint64)
	return ok && gen == observed && s.readyGen.Load() == observed
}

func (s *Server) keepSnapshot(ctx context.Context, observed uint64, detached bool) bool {
	if s.readyGen.Load() != observed {
		return false
	}
	if ctx.Err() != nil && !detached {
		return false
	}
	return true
}

func commitPrinters(view printersView) printersView {
	view.commit = true
	return view
}

func (s *Server) storeArticles(cards []printerCard) {
	s.articlesMu.Lock()
	defer s.articlesMu.Unlock()
	s.articlesSet = true
	s.lastArticles = append([]printerCard(nil), cards...)
}

func (s *Server) storedArticles() ([]printerCard, bool) {
	s.articlesMu.Lock()
	defer s.articlesMu.Unlock()
	if !s.articlesSet {
		return nil, false
	}
	return append([]printerCard(nil), s.lastArticles...), true
}

func sortPrinters(printers []printago.Printer) {
	slices.SortFunc(printers, func(a, b printago.Printer) int {
		if name := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); name != 0 {
			return name
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func degradedPrinterCards(printers []printago.Printer) []printerCard {
	ordered := append([]printago.Printer(nil), printers...)
	sortPrinters(ordered)
	cards := make([]printerCard, 0, len(ordered))
	for _, printer := range ordered {
		status := "unmatched"
		if !printer.IsOnline {
			status = "offline"
		} else if printingJobID(printer) != "" {
			status = "running"
		}
		cards = append(cards, printerCard{
			ID:           printer.ID,
			Name:         printer.Name,
			Status:       status,
			Badge:        BadgeText(status, "", printer.ConfirmedReady),
			ReadyChecked: printer.ConfirmedReady,
		})
	}
	return cards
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
	card.Temps = s.heaterLines(printer.ID)
	current := CurrentJob(printer, active)
	var sample printago.PrintTelemetry
	if current != nil {
		got, err := s.client.GetPrintJobTelemetry(ctx, current.ID)
		if err == nil {
			sample = got
		}
	}
	card.Status = Classify(printer.IsOnline, current, sample.Event, next)
	stat := s.printerStat(printer.ID)
	activity := ""
	if current == nil {
		activity = PrinterActivity(stat.State)
	}
	if activity != "" && (card.Status == "ready" || card.Status == "unmatched") {
		card.Status = "running"
		card.LocalPrint = true
	}
	jobStatus := ""
	if current != nil {
		jobStatus = current.Status
	} else if card.LocalPrint {
		jobStatus = activity
	}
	card.Badge = BadgeText(card.Status, jobStatus, card.ReadyChecked)
	switch {
	case card.LocalPrint:
		card.JobName = localJobName(stat.TaskName)
		card.ShowPlaceholder = true
		card.Progress, card.TimeLeft = runningProgress(printago.PrintTelemetry{}, stat)
	case card.Status == "running":
		card.JobID = current.ID
		card.JobName = panelJobName(current)
		card.ShowPlaceholder = true
		card.Thumbnail = current.PreviewURI()
		card.Materials = s.jobMaterials(ctx, current, variantsByID, materialsByID)
		card.Progress, card.TimeLeft = runningProgress(sample, s.printStat(printer.ID, current.ID))
	case card.Status == "error":
		card.JobID = current.ID
		card.JobName = panelJobName(current)
		card.Thumbnail = current.PreviewURI()
		card.Materials = s.jobMaterials(ctx, current, variantsByID, materialsByID)
		card.Overlay = ErrorOverlay(current, sample.Event)
	case card.Status == "ready":
		card.JobName = panelJobName(next)
		card.Thumbnail = next.PreviewURI()
		card.Materials = s.jobMaterials(ctx, next, variantsByID, materialsByID)
	}
	return card
}

// panelJobName is the part name, else the label, else Print job.
func panelJobName(job *printago.PrintJob) string {
	if job.PartName != "" {
		return job.PartName
	}
	if job.Label != "" {
		return job.Label
	}
	return "Print job"
}

// heaterLines reads heaters for this printer even when the stat's print job
// id is a different job. printStat drops that stat.
func (s *Server) heaterLines(printerID string) []string {
	if s.printerStats == nil {
		return nil
	}
	return FormatHeaters(s.printerStats()[printerID].Heaters)
}

func (s *Server) printerStatMap() map[string]realtime.PrinterStat {
	if s.printerStats == nil {
		return nil
	}
	return s.printerStats()
}

// printerStat returns the latest printer-stats sample for this printer.
func (s *Server) printerStat(printerID string) realtime.PrinterStat {
	if s.printerStats == nil {
		return realtime.PrinterStat{}
	}
	return s.printerStats()[printerID]
}

// printStat returns the live printer-stats sample when it belongs to this job.
func (s *Server) printStat(printerID, jobID string) realtime.PrinterStat {
	if jobID == "" {
		return realtime.PrinterStat{}
	}
	stat := s.printerStat(printerID)
	if stat.PrintJobID != jobID {
		return realtime.PrinterStat{}
	}
	return stat
}

func localJobName(task string) string {
	if task != "" {
		return task
	}
	return "Local print"
}

// runningProgress prefers the live printer-stat percent. timeRemaining on that
// stat is minutes. The telemetry sample's time remaining is seconds.
func runningProgress(sample printago.PrintTelemetry, stat realtime.PrinterStat) (string, string) {
	if stat.PrintPercent != nil {
		left := ""
		if stat.PrintMinutesLeft != nil {
			left = FormatTimeLeft(*stat.PrintMinutesLeft * 60)
		}
		return FormatPercent(*stat.PrintPercent), left
	}
	if sample.Percent == nil {
		return "", ""
	}
	left := ""
	if sample.TimeRemaining != nil {
		left = FormatTimeLeft(*sample.TimeRemaining)
	}
	return FormatPercent(*sample.Percent), left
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

type previewKey struct {
	Jobs     []string            `json:"jobs"`
	Printers []previewKeyPrinter `json:"printers"`
}

type previewKeyPrinter struct {
	ID    string           `json:"id"`
	Tags  []string         `json:"tags"`
	Slots []previewKeySlot `json:"slots"`
}

type previewKeySlot struct {
	ID       string `json:"id"`
	Material string `json:"material"`
	Variant  string `json:"variant"`
}

func (s *Server) previewGroups(ctx context.Context, printers []printago.Printer, slots []printago.PrinterSlot, pending, active []printago.PrintJob) ([]smartqueue.PlanGroup, error) {
	key, ids, ok := previewMatchKey(printers, slots, pending, active)
	if !ok {
		return nil, nil
	}
	if groups, hit, err := s.cachedPreview(key); hit {
		return groups, err
	}
	groups, err := s.fetchPreviewGroups(ctx, ids)
	if ctx.Err() != nil {
		if err != nil {
			slog.Error("web: failed to match print jobs", "error", err)
		}
		return nil, ctx.Err()
	}
	if err != nil {
		slog.Error("web: failed to match print jobs", "error", err)
		groups = nil
	}
	s.storePreview(key, groups, err)
	return groups, err
}

func (s *Server) cachedPreview(key string) ([]smartqueue.PlanGroup, bool, error) {
	s.matchMu.Lock()
	defer s.matchMu.Unlock()
	if !s.matchSet || s.matchKey != key {
		return nil, false, nil
	}
	return s.matchGroups, true, s.matchErr
}

func (s *Server) storePreview(key string, groups []smartqueue.PlanGroup, err error) {
	s.matchMu.Lock()
	defer s.matchMu.Unlock()
	if err != nil && s.matchSet && s.matchKey == key && s.matchErr == nil {
		return
	}
	s.matchKey = key
	s.matchSet = true
	s.matchErr = err
	if err != nil {
		s.matchGroups = nil
		return
	}
	s.matchGroups = groups
}

func (s *Server) fetchPreviewGroups(ctx context.Context, ids []string) ([]smartqueue.PlanGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	result, err := s.client.GroupMatching(ctx, ids)
	if err != nil {
		return nil, err
	}
	if result.Truncated {
		retry, retryErr := s.client.GroupMatching(ctx, missingGroupIDs(ids, result.Groups))
		if retryErr != nil {
			return nil, retryErr
		}
		if retry.Truncated {
			return nil, errors.New("group matching truncated")
		}
		result.Groups = append(result.Groups, retry.Groups...)
	}
	return convertMatchGroups(ctx, s.client, result.Groups)
}

func previewMatchKey(printers []printago.Printer, slots []printago.PrinterSlot, pending, active []printago.PrintJob) (string, []string, bool) {
	ids := parentlessJobIDs(pending)
	idle := idlePrinterList(printers, active)
	if len(ids) == 0 || len(idle) == 0 {
		return "", nil, false
	}
	byPrinter := slotsByPrinter(slots)
	keyPrinters := make([]previewKeyPrinter, 0, len(idle))
	for _, printer := range idle {
		keyPrinters = append(keyPrinters, previewKeyPrinter{
			ID:    printer.ID,
			Tags:  sortedCopy(printer.Tags),
			Slots: keySlots(byPrinter[printer.ID]),
		})
	}
	raw, err := json.Marshal(previewKey{Jobs: ids, Printers: keyPrinters})
	if err != nil {
		return "", nil, false
	}
	return string(raw), ids, true
}

func parentlessJobIDs(pending []printago.PrintJob) []string {
	ids := make([]string, 0, len(pending))
	for _, job := range pending {
		if parentSet(job) {
			continue
		}
		ids = append(ids, job.ID)
	}
	slices.Sort(ids)
	return ids
}

func idlePrinterList(printers []printago.Printer, active []printago.PrintJob) []printago.Printer {
	idle := make([]printago.Printer, 0, len(printers))
	for _, printer := range printers {
		if printer.IsOnline && CurrentJob(printer, active) == nil {
			idle = append(idle, printer)
		}
	}
	slices.SortFunc(idle, func(a, b printago.Printer) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return idle
}

func slotsByPrinter(slots []printago.PrinterSlot) map[string][]printago.PrinterSlot {
	out := make(map[string][]printago.PrinterSlot)
	for _, slot := range slots {
		out[slot.PrinterID] = append(out[slot.PrinterID], slot)
	}
	return out
}

func sortedCopy(tags []string) []string {
	out := append([]string{}, tags...)
	slices.Sort(out)
	if out == nil {
		return []string{}
	}
	return out
}

func keySlots(slots []printago.PrinterSlot) []previewKeySlot {
	ordered := append([]printago.PrinterSlot(nil), slots...)
	slices.SortFunc(ordered, func(a, b printago.PrinterSlot) int {
		return cmp.Compare(a.ID, b.ID)
	})
	out := make([]previewKeySlot, 0, len(ordered))
	for _, slot := range ordered {
		out = append(out, previewKeySlot{
			ID:       slot.ID,
			Material: derefStr(slot.MaterialID),
			Variant:  derefStr(slot.VariantID),
		})
	}
	return out
}

func derefStr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func missingGroupIDs(ids []string, groups []printago.MatchGroup) []string {
	seen := make(map[string]struct{})
	for _, group := range groups {
		for _, id := range group.MemberPrintJobIDs {
			seen[id] = struct{}{}
		}
	}
	missing := make([]string, 0)
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		missing = append(missing, id)
	}
	return missing
}

func convertMatchGroups(ctx context.Context, client printago.ClientInterface, groups []printago.MatchGroup) ([]smartqueue.PlanGroup, error) {
	out := make([]smartqueue.PlanGroup, 0, len(groups))
	for _, group := range groups {
		var checks map[string][]smartqueue.Check
		if needsTroubleshoot(group.Printers) {
			trouble, err := client.MatchingTroubleshoot(ctx, group.RepresentativePrintJobID)
			if err != nil {
				return nil, err
			}
			checks = convertTroubleChecks(trouble)
		}
		out = append(out, smartqueue.PlanGroup{
			MemberIDs:        group.MemberPrintJobIDs,
			RepresentativeID: group.RepresentativePrintJobID,
			Verdicts:         convertVerdicts(group.Printers),
			Checks:           checks,
		})
	}
	return out, nil
}

func needsTroubleshoot(printers []printago.MatchPrinterVerdict) bool {
	for _, printer := range printers {
		if printer.FirstFailedCheck == "tags-match" {
			return true
		}
	}
	return false
}

func convertVerdicts(printers []printago.MatchPrinterVerdict) []smartqueue.Verdict {
	out := make([]smartqueue.Verdict, len(printers))
	for i, printer := range printers {
		out[i] = smartqueue.Verdict{
			PrinterID:        printer.PrinterID,
			Matched:          printer.Matched,
			Compatible:       printer.Compatible,
			FirstFailedCheck: printer.FirstFailedCheck,
		}
	}
	return out
}

func convertTroubleChecks(result printago.MatchingTroubleshootResult) map[string][]smartqueue.Check {
	checks := make(map[string][]smartqueue.Check, len(result.Printers))
	for _, printer := range result.Printers {
		converted := make([]smartqueue.Check, len(printer.Checks))
		for i, check := range printer.Checks {
			comparisons := make([]smartqueue.Comparison, len(check.Comparisons))
			for j, comparison := range check.Comparisons {
				comparisons[j] = smartqueue.Comparison{
					Key:         comparison.Key,
					Requirement: comparison.Requirement,
					Matched:     comparison.Matched,
				}
			}
			converted[i] = smartqueue.Check{
				Code:        check.Code,
				Passed:      check.Passed,
				Comparisons: comparisons,
			}
		}
		checks[printer.PrinterID] = converted
	}
	return checks
}
