package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

const livePingInterval = 30 * time.Second

// Hub fans live queue fragments out to open sockets.
type Hub struct {
	mu        sync.Mutex
	server    *Server
	pingEvery time.Duration
	wake      chan struct{}
	clients   map[*liveConn]struct{}
	view      *QueueView
	succeeded bool
}

type liveConn struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

// NewHub attaches a hub to server. The ping interval is 30 seconds.
func NewHub(server *Server) *Hub {
	h := &Hub{
		server:    server,
		pingEvery: livePingInterval,
		wake:      make(chan struct{}, 1),
		clients:   make(map[*liveConn]struct{}),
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

// Refresh rebuilds the queue view and broadcasts the diff before returning.
func (h *Hub) Refresh(ctx context.Context) {
	h.mu.Lock()
	dead := h.rebuild(ctx)
	h.mu.Unlock()
	closeLive(dead)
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

// Start reads the queue after plan publishes until ctx is canceled.
func (h *Hub) Start(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
			h.Refresh(ctx)
		}
	}
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("page") != "queue" {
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
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	clearConnDeadlines(w)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h.mu.Lock()
	dead := h.ensureView(ctx)
	client := &liveConn{conn: conn}
	h.clients[client] = struct{}{}
	msg := snapshotMessage(h.view)
	writeErr := client.writeMsg(ctx, msg)
	if writeErr != nil {
		delete(h.clients, client)
	}
	pingEvery := h.pingEvery
	h.mu.Unlock()
	closeLive(dead)
	if writeErr != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return
	}

	go h.ping(ctx, client, pingEvery)
	h.readLoop(ctx, client)
}

func (h *Hub) ensureView(ctx context.Context) []*liveConn {
	if h.succeeded {
		return nil
	}
	return h.rebuild(ctx)
}

func (h *Hub) rebuild(ctx context.Context) []*liveConn {
	next := h.server.BuildQueueView(ctx, h.view)
	msgs := Diff(h.view, next)
	if !loadFailed(next) {
		h.succeeded = true
	}
	h.view = next
	return h.send(ctx, msgs)
}

func (h *Hub) send(ctx context.Context, msgs []LiveMessage) []*liveConn {
	if len(msgs) == 0 {
		return nil
	}
	var dead []*liveConn
	for client := range h.clients {
		failed := false
		for _, msg := range msgs {
			if err := client.writeMsg(ctx, msg); err != nil {
				failed = true
				break
			}
		}
		if failed {
			delete(h.clients, client)
			dead = append(dead, client)
		}
	}
	return dead
}

func (h *Hub) readLoop(ctx context.Context, client *liveConn) {
	defer func() {
		h.mu.Lock()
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

func (c *liveConn) writeMsg(ctx context.Context, msg LiveMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.conn.Write(ctx, websocket.MessageText, data)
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
	return strings.HasPrefix(view.Banner, "Failed to load print jobs: ") ||
		strings.HasPrefix(view.Banner, "Failed to load printers: ") ||
		strings.HasPrefix(view.Banner, "Failed to load printer slots: ") ||
		strings.HasPrefix(view.Banner, "Failed to load materials: ") ||
		strings.HasPrefix(view.Banner, "Failed to load material variants: ")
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
