package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

const (
	livePingInterval = 30 * time.Second
	liveWriteTimeout = 5 * time.Second
)

// Hub fans live queue and printers fragments out to open sockets.
type Hub struct {
	mu               sync.Mutex
	server           *Server
	pingEvery        time.Duration
	writeTimeout     time.Duration
	wake             chan struct{}
	telemetry        chan struct{}
	telemetryVersion uint64
	clients          map[*liveConn]struct{}
	view             *QueueView
	printers         *printersLiveView
	succeeded        bool
	// printersSucceeded is set when a printers view is committed that is not a
	// load failure. Opening a printers socket refreshes until that happens.
	printersSucceeded bool
	// seq is the next read's start order. queueApplied and printersApplied are
	// the newest start orders whose queue view and printers view were committed.
	// A queue-only commit does not advance printersApplied. nextPrinter is the
	// badge last queued for the existing clients. All of these are guarded by mu.
	statusVersion    uint64
	seq              uint64
	queueApplied     uint64
	printersApplied  uint64
	nextPrinter      string
	nextPrinterKnown bool
}

type liveConn struct {
	conn *websocket.Conn
	// page is queue or printers. It selects which diff this socket receives.
	page string
	// mu guards Conn.Write and Conn.Ping. It is never held while Hub.mu is held.
	mu sync.Mutex

	// Guarded by Hub.mu. An opening snapshot may have newer health than
	// the last refresh, so compare against this socket's last queued text.
	dataStatus string
	pending    []LiveMessage
	writing    bool
	closed     bool
}

// printersLiveView is one rendered printers fragment, ready to compare.
type printersLiveView struct {
	source   *presentation
	rendered printersView
	Banner   string
	Grid     bool
	HTML     string
	Articles []printerArticle
	// HA is the data-ha value on #printers-live. Empty means the attribute is absent.
	HA string
}

// printerArticle is one ordered printer block. HTML is the article markup.
type printerArticle struct {
	ID   string
	HTML string
}

// NewHub attaches a hub to server. The ping interval is 30 seconds.
func NewHub(server *Server) *Hub {
	h := &Hub{
		server:       server,
		pingEvery:    livePingInterval,
		writeTimeout: liveWriteTimeout,
		wake:         make(chan struct{}, 1),
		telemetry:    make(chan struct{}, 1),
		clients:      make(map[*liveConn]struct{}),
	}
	server.hub = h
	return h
}

// SetPingInterval overrides the production ping interval.
func (h *Hub) SetPingInterval(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pingEvery = d
}

// SetWriteTimeout overrides how long one socket write may block.
func (h *Hub) SetWriteTimeout(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writeTimeout = d
}

// Refresh rebuilds the queue view and the printers view, queues each client's diff, and waits
// for writers it starts. Both reads, including group matching, run without Hub.mu. A printers
// failure does not replace the queue view, and a queue failure does not replace the printers view.
// A read that started earlier does not replace a view committed by a read that started later.
// A queue-only commit does not discard an older printers result or advance the printers sequence.
// A socket that is already writing keeps the new diff behind bytes already in flight.
// A canceled read leaves that view in place, unless it is the ready-post refresh
// that already read the posted confirm: that refresh finishes matching and may commit.
// A printers view read before the latest successful confirm does not commit.
// When both reads are canceled, Refresh broadcasts nothing.
func (h *Hub) Refresh(ctx context.Context) {
	h.refresh(ctx, true)
}

func (h *Hub) refresh(ctx context.Context, wait bool) {
	if ctx.Err() != nil {
		return
	}
	h.mu.Lock()
	h.seq++
	seq := h.seq
	version := h.telemetryVersion
	previous := h.view
	h.mu.Unlock()

	p := h.server.presentation()
	next := h.server.buildQueueView(ctx, previous, p)
	queueOK := ctx.Err() == nil

retryPrinters:
	var nextPrinters *printersLiveView
	printersBadge := ""
	printersBadgeKnown := false
	printersOK := false
	if ctx.Err() == nil {
		built := h.server.buildPrintersView(ctx, p)
		if built.commit {
			nextPrinters = parsePrintersLive(built.HTML)
			nextPrinters.source = p
			nextPrinters.rendered = built
			printersOK = true
			printersBadge = built.NextPrinter
			printersBadgeKnown = built.NextPrinterKnown
		}
	}
	if !queueOK && !printersOK {
		return
	}

	text := h.lockWithStatus()
	commitQueue := queueOK && seq >= h.queueApplied
	commitPrinters := printersOK && seq >= h.printersApplied
	// A telemetry commit must not discard an in-flight collection change.
	// Re-read only printer inputs if its samples were superseded.
	if commitPrinters && p != nil && version != h.telemetryVersion {
		version = h.telemetryVersion
		h.mu.Unlock()
		goto retryPrinters
	}
	if !commitQueue && !commitPrinters {
		h.mu.Unlock()
		return
	}
	var queueMsgs, printerMsgs []LiveMessage
	if commitQueue {
		queueMsgs = Diff(h.view, next)
		if !loadFailed(next) {
			h.succeeded = true
		}
		h.view = next
		h.queueApplied = seq
	}
	if commitPrinters {
		printerMsgs = printersDiff(h.printers, nextPrinters)
		if !printersLoadFailed(nextPrinters) {
			h.printersSucceeded = true
		}
		h.printers = nextPrinters
		h.printersApplied = seq
	}
	var status []LiveMessage
	if badge, known := nextPrinterFrame(commitPrinters, printersBadgeKnown, printersBadge, commitQueue && seq >= h.printersApplied && version == h.telemetryVersion, next); known {
		if !h.nextPrinterKnown || badge != h.nextPrinter {
			status = append(status, LiveMessage{Type: "next-printer", Text: badge})
			h.nextPrinter = badge
			h.nextPrinterKnown = true
		}
	}
	timeout := h.writeTimeout
	starters := h.enqueuePages(h.clientSlice(), queueMsgs, printerMsgs, text, status)
	h.mu.Unlock()

	broadcastCtx := ctx
	if ctx.Err() != nil {
		broadcastCtx = context.WithoutCancel(ctx)
	}
	if wait {
		h.drop(h.writeClients(broadcastCtx, starters, timeout))
	} else {
		h.startWriters(broadcastCtx, starters, timeout)
	}
}

// nextPrinterFrame chooses the badge from the printers build when that build
// committed a known value, otherwise from the queue build. A build that did
// not commit, or that did not read the printers, leaves the previous badge.
func nextPrinterFrame(commitPrinters, printersKnown bool, printersBadge string, commitQueue bool, queue *QueueView) (string, bool) {
	if commitPrinters && printersKnown {
		return printersBadge, true
	}
	if commitQueue && queue != nil && queue.NextPrinterKnown {
		return queue.NextPrinter, true
	}
	return "", false
}

// PlanListener is installed on the scheduler. It wakes the hub and does not read REST.
func (h *Hub) PlanListener() func(*smartqueue.Plan) {
	return func(*smartqueue.Plan) {
		select {
		case h.wake <- struct{}{}:
		default:
		}
	}
}

// Health transitions can precede a new plan or any collection change.
func (h *Hub) Start(ctx context.Context) {
	var changes <-chan printago.Change
	if store, ok := h.server.client.(interface {
		SubscribeChanges() (<-chan printago.Change, func())
	}); ok {
		var unsubscribe func()
		changes, unsubscribe = store.SubscribeChanges()
		defer unsubscribe()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			// Every collection revision can invalidate assignments on both pages.
			h.refresh(ctx, false)
		case <-h.telemetry:
			h.refreshTelemetry(ctx)
		case <-h.wake:
			h.refresh(ctx, false)
		}
	}
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	page := r.URL.Query().Get("page")
	if page != "queue" && page != "printers" {
		writePlain(w, http.StatusBadRequest, "unknown page")
		return
	}
	if !headerHasToken(r.Header, "Connection", "upgrade") || !headerHasToken(r.Header, "Upgrade", "websocket") {
		writePlain(w, http.StatusBadRequest, "bad request")
		return
	}
	if s.hub == nil {
		writePlain(w, http.StatusInternalServerError, "live updates are not running")
		return
	}
	s.hub.serve(w, r)
}

func (h *Hub) serve(w http.ResponseWriter, r *http.Request) {
	page := r.URL.Query().Get("page")
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	clearConnDeadlines(w)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h.mu.Lock()
	needRead := !h.succeeded
	if page == "printers" {
		needRead = !h.printersSucceeded
	}
	h.mu.Unlock()
	if needRead {
		h.Refresh(ctx)
	}

	client := &liveConn{conn: conn, page: page}
	starters, timeout, pingEvery := h.openClient(client)
	if dead := h.writeClients(ctx, starters, timeout); len(dead) > 0 {
		h.drop(dead)
		return
	}

	go h.ping(ctx, client, pingEvery)
	h.readLoop(ctx, client)
}

// lockWithStatus returns with h.mu held. Read the store without the hub
// lock and retry if another opening or refresh committed a status meanwhile.
func (h *Hub) lockWithStatus() string {
	h.mu.Lock()
	for {
		version := h.statusVersion
		h.mu.Unlock()
		text := h.server.dataStatusText()
		h.mu.Lock()
		if h.statusVersion == version {
			h.statusVersion++
			return text
		}
	}
}

// openClient registers client and queues its opening snapshot.
// A nil printers view is an empty snapshot. The lock is released on panic.
func (h *Hub) openClient(client *liveConn) ([]*liveConn, time.Duration, time.Duration) {
	text := h.lockWithStatus()
	defer h.mu.Unlock()
	h.clients[client] = struct{}{}
	client.dataStatus = text
	var snap LiveMessage
	if client.page == "printers" {
		html := ""
		if h.printers != nil {
			html = h.printers.HTML
		}
		snap = LiveMessage{Type: "snapshot", HTML: html}
	} else {
		snap = snapshotMessage(h.view)
	}
	// A browser may have missed the last badge change while disconnected.
	if h.nextPrinterKnown && h.server.printerStats != nil {
		badge := h.nextPrinter
		snap.NextPrinter = &badge
	}
	starters := h.enqueue([]*liveConn{client}, []LiveMessage{
		snap,
		{Type: "data-status", Text: client.dataStatus},
	})
	return starters, h.writeTimeout, h.pingEvery
}

func (h *Hub) clientSlice() []*liveConn {
	clients := make([]*liveConn, 0, len(h.clients))
	for client := range h.clients {
		clients = append(clients, client)
	}
	return clients
}

// enqueue appends msgs to each open client. The caller holds h.mu.
// Clients that were not already writing are returned so the caller can start them.
func (h *Hub) enqueue(clients []*liveConn, msgs []LiveMessage) []*liveConn {
	if len(msgs) == 0 {
		return nil
	}
	var starters []*liveConn
	for _, client := range clients {
		if client.closed {
			continue
		}
		client.pending = append(client.pending, msgs...)
		if !client.writing {
			client.writing = true
			starters = append(starters, client)
		}
	}
	return starters
}

// enqueuePages appends the diff for each client's page, then status when it changed.
// The caller holds h.mu. Clients that were not already writing are returned so the caller can start them.
func (h *Hub) enqueuePages(clients []*liveConn, queueMsgs, printerMsgs []LiveMessage, text string, status []LiveMessage) []*liveConn {
	var starters []*liveConn
	for _, client := range clients {
		if client.closed {
			continue
		}
		var msgs []LiveMessage
		if client.page == "printers" {
			msgs = append(msgs, printerMsgs...)
		} else {
			msgs = append(msgs, queueMsgs...)
		}
		if client.dataStatus != text {
			msgs = append(msgs, LiveMessage{Type: "data-status", Text: text})
			client.dataStatus = text
		}
		msgs = append(msgs, status...)
		if len(msgs) == 0 {
			continue
		}
		client.pending = append(client.pending, msgs...)
		if !client.writing {
			client.writing = true
			starters = append(starters, client)
		}
	}
	return starters
}

// Background events must keep draining even if one socket stalls. Only
// clients without a running writer appear in starters.
func (h *Hub) startWriters(ctx context.Context, starters []*liveConn, timeout time.Duration) {
	for _, client := range starters {
		go func() {
			if err := h.drain(ctx, client, timeout); err != nil {
				h.drop([]*liveConn{client})
			}
		}()
	}
}

// writeClients drains starters. Each starter has writing set. h.mu is not held.
func (h *Hub) writeClients(ctx context.Context, clients []*liveConn, timeout time.Duration) []*liveConn {
	if len(clients) == 0 {
		return nil
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var dead []*liveConn
	for _, client := range clients {
		wg.Add(1)
		go func(client *liveConn) {
			defer wg.Done()
			if err := h.drain(ctx, client, timeout); err != nil {
				mu.Lock()
				dead = append(dead, client)
				mu.Unlock()
			}
		}(client)
	}
	wg.Wait()
	return dead
}

// drain writes the client's queued frames in order. It releases h.mu before any socket write.
func (h *Hub) drain(ctx context.Context, client *liveConn, timeout time.Duration) error {
	for {
		h.mu.Lock()
		if client.closed {
			client.writing = false
			client.pending = nil
			h.mu.Unlock()
			return nil
		}
		batch := client.pending
		client.pending = nil
		if len(batch) == 0 {
			client.writing = false
			h.mu.Unlock()
			return nil
		}
		h.mu.Unlock()

		if err := client.writeMsgs(ctx, batch, timeout); err != nil {
			h.mu.Lock()
			client.closed = true
			client.pending = nil
			client.writing = false
			h.mu.Unlock()
			return err
		}
	}
}

func (h *Hub) drop(clients []*liveConn) {
	if len(clients) == 0 {
		return
	}
	h.mu.Lock()
	for _, client := range clients {
		client.closed = true
		client.pending = nil
		delete(h.clients, client)
	}
	h.mu.Unlock()
	closeLive(clients)
}

func (h *Hub) readLoop(ctx context.Context, client *liveConn) {
	defer func() {
		h.mu.Lock()
		client.closed = true
		client.pending = nil
		delete(h.clients, client)
		h.mu.Unlock()
		_ = client.conn.Close(websocket.StatusNormalClosure, "")
	}()
	for {
		if _, _, err := client.conn.Read(ctx); err != nil {
			return
		}
	}
}

func (h *Hub) ping(ctx context.Context, client *liveConn, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	timeout := every
	if timeout < time.Second {
		timeout = time.Second
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := client.ping(pingCtx)
			cancel()
			if err != nil {
				_ = client.conn.Close(websocket.StatusGoingAway, "")
				return
			}
		}
	}
}

// liveBeforeWrite, when set by tests, runs before the connection lock so a
// refresh can commit while an older socket write has not started.
var liveBeforeWrite func()

func (c *liveConn) writeMsgs(ctx context.Context, msgs []LiveMessage, timeout time.Duration) error {
	if liveBeforeWrite != nil {
		liveBeforeWrite()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeLocked(ctx, msgs, timeout)
}

func (c *liveConn) writeLocked(ctx context.Context, msgs []LiveMessage, timeout time.Duration) error {
	for _, msg := range msgs {
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		writeCtx, cancel := context.WithTimeout(ctx, timeout)
		err = c.conn.Write(writeCtx, websocket.MessageText, data)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *liveConn) ping(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.Ping(ctx)
}

func snapshotMessage(view *QueueView) LiveMessage {
	return LiveMessage{Type: "snapshot", HTML: view.SnapshotHTML}
}

func loadFailed(view *QueueView) bool {
	if view == nil {
		return true
	}
	return loadBanner(view.Banner)
}

func printersLoadFailed(view *printersLiveView) bool {
	if view == nil {
		return true
	}
	return loadBanner(view.Banner)
}

func loadBanner(banner string) bool {
	return strings.HasPrefix(banner, "Failed to load print jobs: ") ||
		strings.HasPrefix(banner, "Failed to load printers: ") ||
		strings.HasPrefix(banner, "Failed to load printer slots: ") ||
		strings.HasPrefix(banner, "Failed to load materials: ") ||
		strings.HasPrefix(banner, "Failed to load material variants: ")
}

// printersDiff returns the messages that turn previous into next.
// A nil previous view, a banner change, a data-ha change, or the grid appearing
// or disappearing yields a single snapshot. Otherwise it returns removes for
// disappeared ids, then upserts in reverse display order for articles whose
// html or before changed. before is the next printer id, or "" when the article is last.
func printersDiff(previous, next *printersLiveView) []LiveMessage {
	if previous == nil || previous.Banner != next.Banner || previous.Grid != next.Grid || previous.HA != next.HA {
		return []LiveMessage{{
			Type: "snapshot",
			HTML: next.HTML,
		}}
	}

	nextID := make(map[string]struct{}, len(next.Articles))
	for _, article := range next.Articles {
		nextID[article.ID] = struct{}{}
	}
	var msgs []LiveMessage
	for _, article := range previous.Articles {
		if _, ok := nextID[article.ID]; !ok {
			msgs = append(msgs, LiveMessage{Type: "remove", ID: article.ID})
		}
	}

	prevHTML := make(map[string]string, len(previous.Articles))
	prevBefore := make(map[string]string, len(previous.Articles))
	for i, article := range previous.Articles {
		prevHTML[article.ID] = article.HTML
		prevBefore[article.ID] = articleBefore(previous.Articles, i)
	}
	var upserts []LiveMessage
	for i, article := range next.Articles {
		before := articleBefore(next.Articles, i)
		html, seen := prevHTML[article.ID]
		if seen && html == article.HTML && prevBefore[article.ID] == before {
			continue
		}
		upserts = append(upserts, LiveMessage{
			Type:   "upsert",
			ID:     article.ID,
			Before: before,
			HTML:   article.HTML,
		})
	}
	for i := len(upserts) - 1; i >= 0; i-- {
		msgs = append(msgs, upserts[i])
	}
	return msgs
}

func articleBefore(articles []printerArticle, i int) string {
	if i+1 < len(articles) {
		return articles[i+1].ID
	}
	return ""
}

func parsePrintersLive(html string) *printersLiveView {
	view := &printersLiveView{
		HTML: html,
		Grid: strings.Contains(html, `<div id="printers">`),
		HA:   printersDataHA(html),
	}
	const open = `<div class="error">`
	if i := strings.Index(html, open); i >= 0 {
		rest := html[i+len(open):]
		if end := strings.Index(rest, "</div>"); end >= 0 {
			view.Banner = rest[:end]
		}
	}
	rest := html
	for {
		i := strings.Index(rest, "<article ")
		if i < 0 {
			break
		}
		rest = rest[i:]
		end := strings.Index(rest, "</article>")
		if end < 0 {
			break
		}
		article := rest[:end+len("</article>")]
		rest = rest[end+len("</article>"):]
		view.Articles = append(view.Articles, printerArticle{
			ID:   printerArticleID(article),
			HTML: article,
		})
	}
	return view
}

func printersDataHA(html string) string {
	const id = `id="printers-live"`
	i := strings.Index(html, id)
	if i < 0 {
		return ""
	}
	end := strings.IndexByte(html[i:], '>')
	if end < 0 {
		return ""
	}
	tag := html[i : i+end]
	const attr = `data-ha="`
	j := strings.Index(tag, attr)
	if j < 0 {
		return ""
	}
	rest := tag[j+len(attr):]
	k := strings.IndexByte(rest, '"')
	if k < 0 {
		return ""
	}
	return rest[:k]
}

func printerArticleID(article string) string {
	const marker = `id="printer-`
	i := strings.Index(article, marker)
	if i < 0 {
		return ""
	}
	rest := article[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func closeLive(conns []*liveConn) {
	for _, client := range conns {
		_ = client.conn.Close(websocket.StatusGoingAway, "")
	}
}

func clearConnDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Time{}); err != nil {
		slog.Error("web: clear live read deadline", "error", err)
	}
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		slog.Error("web: clear live write deadline", "error", err)
	}
}

func writePlain(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		slog.Error("web: live response", "error", err)
	}
}

func headerHasToken(header http.Header, key, token string) bool {
	for _, part := range strings.Split(header.Get(key), ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// TelemetryChanged coalesces progress, heater, light and plug notifications.
func (h *Hub) TelemetryChanged() {
	select {
	case h.telemetry <- struct{}{}:
	default:
	}
}

// Reuse the exact collection/plan pair behind the published articles. If a
// full refresh won the race, resample against its new printer order.
func (h *Hub) refreshTelemetry(ctx context.Context) {
	for ctx.Err() == nil {
		h.mu.Lock()
		base := h.printers
		if base == nil || base.source == nil {
			// Fence a first snapshot that may already have sampled telemetry.
			h.telemetryVersion++
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		next := h.server.updateTelemetry(base)
		h.mu.Lock()
		if h.printers != base {
			h.mu.Unlock()
			continue
		}
		h.telemetryVersion++
		h.printers = next
		var badge []LiveMessage
		if next.rendered.NextPrinter != h.nextPrinter {
			h.nextPrinter = next.rendered.NextPrinter
			badge = []LiveMessage{{Type: "next-printer", Text: h.nextPrinter}}
		}
		frames := append(printersDiff(base, next), badge...)
		var starters []*liveConn
		for client := range h.clients {
			msgs := badge
			if client.page == "printers" {
				msgs = frames
			}
			starters = append(starters, h.enqueue([]*liveConn{client}, msgs)...)
		}
		timeout := h.writeTimeout
		h.mu.Unlock()
		h.startWriters(ctx, starters, timeout)
		return
	}
}

func (s *Server) updateTelemetry(base *printersLiveView) *printersLiveView {
	p := base.source
	next := *base
	next.Articles = slices.Clone(base.Articles)
	cards := slices.Clone(base.rendered.cards)
	stats := s.printerStatMap()
	ha, _ := s.applyPlugStates(cards)
	progress := false
	for i, printer := range p.printers {
		stat := stats[printer.ID]
		old := base.rendered.cards[i]
		chamber := s.chamberOn(printer.ID, stat)
		changed := stat.ProgressChanged(base.rendered.stats[printer.ID])
		progress = progress || changed
		if !changed && old.ChamberOn == chamber && old.PlugState == cards[i].PlugState && slices.Equal(old.Temps, FormatHeaters(stat.Heaters)) {
			continue
		}
		card := printerCardFor(p, printer, stat)
		card.Plug, card.PlugState, card.ChamberOn = cards[i].Plug, cards[i].PlugState, chamber
		cards[i] = card
		html := s.renderPrintersTemplate("printer-article", card)
		next.HTML = strings.Replace(next.HTML, next.Articles[i].HTML, html, 1)
		next.Articles[i].HTML = html
	}
	if ha != base.HA {
		next.HTML = s.renderPrintersTemplate("printers-live", printersLiveData{Banner: base.rendered.banner, Printers: cards, HA: ha, HASet: true})
		next.HA = ha
	}
	if progress {
		next.rendered.NextPrinter = NextPrinterAvailable(p.printers, p.active, stats)
	}
	next.rendered.HTML = next.HTML
	next.rendered.cards = cards
	next.rendered.stats = stats
	return &next
}
