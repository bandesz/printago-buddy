package homeassistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	statusConnecting = "connecting"
	statusUp         = "up"
	statusDown       = "down"
	maxPlugs         = 256
	dialTimeout      = 10 * time.Second
	readLimit        = 8 << 20
)

// Plugs is the page's view of Home Assistant plug switches.
type Plugs interface {
	Status() string
	State(entityID string) string
	Set(ctx context.Context, entityID string, on bool) error
}

var (
	_      Plugs = (*Session)(nil)
	plugID       = regexp.MustCompile(`^switch\.[a-z0-9_]+_plug$`)
)

type cachedEntity struct {
	state       string
	lastUpdated time.Time
}

type dialFunc func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error)

// Session is one Home Assistant websocket connection.
type Session struct {
	url   string
	token string

	statusMu sync.Mutex
	status   string

	mu    sync.Mutex
	cache map[string]cachedEntity

	onChange func()
	dial     dialFunc
}

// New starts a session in the connecting status.
func New(url, token string) *Session {
	return &Session{
		url:    url,
		token:  token,
		status: statusConnecting,
		cache:  map[string]cachedEntity{},
	}
}

// Status reports connecting, up, or down.
func (s *Session) Status() string {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.status
}

func (s *Session) setStatus(status string) {
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
}

// State reports on, off, or "" when the plug is not a usable switch state.
func (s *Session) State(entityID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.cache[entityID]
	if !ok || (item.state != "on" && item.state != "off") {
		return ""
	}
	return item.state
}

// Set changes a plug. The call is not implemented yet.
func (s *Session) Set(ctx context.Context, entityID string, on bool) error {
	return errors.New("not implemented yet")
}

// SetOnChange registers a callback invoked after the session reaches up.
func (s *Session) SetOnChange(fn func()) {
	s.onChange = fn
}

// SetDial replaces the websocket dial used by Run.
func (s *Session) SetDial(fn dialFunc) {
	s.dial = fn
}

// Run dials once and reads until ctx is canceled.
// A failed attempt sets down, clears the cache, and waits for cancel.
func (s *Session) Run(ctx context.Context) error {
	if err := s.attempt(ctx); err != nil && ctx.Err() == nil {
		slog.Error("homeassistant: connection failed", "error", err)
		s.fail()
		<-ctx.Done()
	}
	return nil
}

func (s *Session) fail() {
	s.mu.Lock()
	s.cache = map[string]cachedEntity{}
	s.mu.Unlock()
	s.setStatus(statusDown)
}

func (s *Session) attempt(ctx context.Context) error {
	conn, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	if err := expectType(ctx, conn, "auth_required"); err != nil {
		return err
	}
	if err := writeJSON(ctx, conn, struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}{Type: "auth", AccessToken: s.token}); err != nil {
		return err
	}
	if err := readAuthResult(ctx, conn); err != nil {
		return err
	}
	if err := writeJSON(ctx, conn, clientCommand{ID: 1, Type: "get_states"}); err != nil {
		return err
	}
	var states []entityState
	if err := readResult(ctx, conn, 1, &states); err != nil {
		return err
	}
	s.replaceCache(cacheFromStates(states))
	if err := writeJSON(ctx, conn, clientCommand{ID: 2, Type: "subscribe_events", EventType: "state_changed"}); err != nil {
		return err
	}
	if err := readResult(ctx, conn, 2, nil); err != nil {
		return err
	}
	s.setStatus(statusUp)
	slog.Info("homeassistant: connected")
	s.notify()
	return readForever(ctx, conn)
}

func (s *Session) open(ctx context.Context) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	dial := s.dial
	if dial == nil {
		dial = defaultDial
	}
	conn, _, err := dial(dialCtx, s.url)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(readLimit)
	return conn, nil
}

func defaultDial(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, url, nil)
}

func (s *Session) replaceCache(next map[string]cachedEntity) {
	s.mu.Lock()
	s.cache = next
	s.mu.Unlock()
}

func (s *Session) notify() {
	fn := s.onChange
	if fn == nil {
		return
	}
	go fn()
}

func cacheFromStates(states []entityState) map[string]cachedEntity {
	next := make(map[string]cachedEntity)
	n := 0
	for _, st := range states {
		if !plugID.MatchString(st.EntityID) {
			continue
		}
		if n >= maxPlugs {
			break
		}
		n++
		state := st.State
		if state != "on" && state != "off" {
			state = "unavailable"
		}
		item := cachedEntity{state: state}
		if st.LastUpdated != "" {
			if ts, err := time.Parse(time.RFC3339Nano, st.LastUpdated); err == nil {
				item.lastUpdated = ts
			}
		}
		next[st.EntityID] = item
	}
	return next
}

type clientCommand struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`
	EventType string `json:"event_type,omitempty"`
}

type entityState struct {
	EntityID    string `json:"entity_id"`
	State       string `json:"state"`
	LastUpdated string `json:"last_updated"`
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func readJSON(ctx context.Context, conn *websocket.Conn, dest any) error {
	_, data, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dest)
}

func readMessageType(ctx context.Context, conn *websocket.Conn) (string, error) {
	var msg struct {
		Type string `json:"type"`
	}
	if err := readJSON(ctx, conn, &msg); err != nil {
		return "", err
	}
	return msg.Type, nil
}

func expectType(ctx context.Context, conn *websocket.Conn, want string) error {
	got, err := readMessageType(ctx, conn)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("expected %s, got %s", want, got)
	}
	return nil
}

func readAuthResult(ctx context.Context, conn *websocket.Conn) error {
	got, err := readMessageType(ctx, conn)
	if err != nil {
		return err
	}
	switch got {
	case "auth_ok":
		return nil
	case "auth_invalid":
		return errors.New("authentication failed")
	default:
		return fmt.Errorf("expected auth_ok, got %s", got)
	}
}

func readResult(ctx context.Context, conn *websocket.Conn, id int, dest any) error {
	var msg struct {
		ID      int             `json:"id"`
		Type    string          `json:"type"`
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if err := readJSON(ctx, conn, &msg); err != nil {
		return err
	}
	if msg.Type != "result" || msg.ID != id || !msg.Success {
		return errors.New("command failed")
	}
	if dest == nil || len(msg.Result) == 0 || string(msg.Result) == "null" {
		return nil
	}
	return json.Unmarshal(msg.Result, dest)
}

func readForever(ctx context.Context, conn *websocket.Conn) error {
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return err
		}
	}
}
