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
	statusConnecting    = "connecting"
	statusUp            = "up"
	statusDown          = "down"
	maxPlugs            = 256
	dialTimeout         = 10 * time.Second
	readLimit           = 8 << 20
	defaultPingInterval = 30 * time.Second
	defaultPingTimeout  = 10 * time.Second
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

	pingInterval    time.Duration
	pingTimeout     time.Duration
	reconnectDelays []time.Duration
}

// New starts a session in the connecting status.
func New(url, token string) *Session {
	return &Session{
		url:          url,
		token:        token,
		status:       statusConnecting,
		cache:        map[string]cachedEntity{},
		pingInterval: defaultPingInterval,
		pingTimeout:  defaultPingTimeout,
		reconnectDelays: []time.Duration{
			time.Second,
			2 * time.Second,
			4 * time.Second,
			8 * time.Second,
			16 * time.Second,
			30 * time.Second,
		},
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

// SetOnChange registers a callback invoked after the session reaches up, after an applied plug change, and after a drop.
func (s *Session) SetOnChange(fn func()) {
	s.onChange = fn
}

// SetDial replaces the websocket dial used by Run.
func (s *Session) SetDial(fn dialFunc) {
	s.dial = fn
}

// SetPingInterval sets the idle time before a ping.
func (s *Session) SetPingInterval(d time.Duration) {
	s.pingInterval = d
}

// SetPingTimeout sets how long a ping result may take.
func (s *Session) SetPingTimeout(d time.Duration) {
	s.pingTimeout = d
}

// SetReconnectDelays replaces the delays between connection attempts.
func (s *Session) SetReconnectDelays(delays []time.Duration) {
	s.reconnectDelays = delays
}

// Run keeps dialing until ctx is canceled.
// A finished failure sets down, clears the cache, calls OnChange, and dials again after the reconnect delay.
func (s *Session) Run(ctx context.Context) error {
	delayIdx := 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		reset, err := s.attempt(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.Error("homeassistant: connection failed", "error", err)
			s.fail()
		}
		if reset {
			delayIdx = 0
		}
		if err := s.waitReconnect(ctx, delayIdx); err != nil {
			return nil
		}
		if delayIdx < len(s.reconnectDelays)-1 {
			delayIdx++
		}
	}
}

func (s *Session) waitReconnect(ctx context.Context, idx int) error {
	delay := s.reconnectDelays[idx]
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Session) fail() {
	s.mu.Lock()
	s.cache = map[string]cachedEntity{}
	s.mu.Unlock()
	s.setStatus(statusDown)
	s.notify()
}

func (s *Session) attempt(ctx context.Context) (resetDelay bool, err error) {
	conn, err := s.open(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	if err := expectType(ctx, conn, "auth_required"); err != nil {
		return false, err
	}
	if err := writeJSON(ctx, conn, struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}{Type: "auth", AccessToken: s.token}); err != nil {
		return false, err
	}
	if err := readAuthResult(ctx, conn); err != nil {
		return false, err
	}
	if err := writeJSON(ctx, conn, clientCommand{ID: 1, Type: "get_states"}); err != nil {
		return true, err
	}
	var states []entityState
	if err := readResult(ctx, conn, 1, &states); err != nil {
		return true, err
	}
	s.replaceCache(cacheFromStates(states))
	if err := writeJSON(ctx, conn, clientCommand{ID: 2, Type: "subscribe_events", EventType: "state_changed"}); err != nil {
		return true, err
	}
	if err := readResult(ctx, conn, 2, nil); err != nil {
		return true, err
	}
	s.setStatus(statusUp)
	slog.Info("homeassistant: connected")
	s.notify()
	return true, s.readForever(ctx, conn)
}

func (s *Session) open(ctx context.Context) (*websocket.Conn, error) {
	socketURL, err := WebSocketURL(s.url)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	dial := s.dial
	if dial == nil {
		dial = defaultDial
	}
	conn, _, err := dial(dialCtx, socketURL)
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
		item := cachedEntity{state: storedState(st.State)}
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

func storedState(state string) string {
	if state != "on" && state != "off" {
		return "unavailable"
	}
	return state
}

type wsMessage struct {
	data []byte
	err  error
}

func (s *Session) readForever(ctx context.Context, conn *websocket.Conn) error {
	incoming := make(chan wsMessage, 1)
	readCtx, cancelRead := context.WithCancel(ctx)
	readerDone := make(chan struct{})
	go readSocket(readCtx, conn, incoming, readerDone)
	defer func() {
		cancelRead()
		<-readerDone
	}()

	interval := s.pingInterval
	timeout := s.pingTimeout
	nextID := 3
	for {
		msg, got, err := readUntilPing(ctx, incoming, interval)
		if err != nil {
			return err
		}
		if got {
			if msg.err != nil {
				return msg.err
			}
			s.handleInbound(msg.data)
			continue
		}
		id := nextID
		nextID++
		if err := writeJSON(ctx, conn, clientCommand{ID: id, Type: "ping"}); err != nil {
			return err
		}
		if err := s.waitForPing(ctx, incoming, id, timeout); err != nil {
			return err
		}
	}
}

func readSocket(ctx context.Context, conn *websocket.Conn, incoming chan<- wsMessage, done chan struct{}) {
	defer close(done)
	for {
		_, data, err := conn.Read(ctx)
		select {
		case incoming <- wsMessage{data: data, err: err}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

func readUntilPing(ctx context.Context, incoming <-chan wsMessage, interval time.Duration) (wsMessage, bool, error) {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return wsMessage{}, false, ctx.Err()
	case msg := <-incoming:
		return msg, true, nil
	case <-timer.C:
		select {
		case msg := <-incoming:
			return msg, true, nil
		default:
			if err := ctx.Err(); err != nil {
				return wsMessage{}, false, err
			}
			return wsMessage{}, false, nil
		}
	}
}

func (s *Session) waitForPing(ctx context.Context, incoming <-chan wsMessage, id int, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-incoming:
			done, err := s.takePing(msg, id)
			if done || err != nil {
				return err
			}
		case <-timer.C:
			select {
			case msg := <-incoming:
				done, err := s.takePing(msg, id)
				if done || err != nil {
					return err
				}
			default:
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return errors.New("ping timeout")
		}
	}
}

func (s *Session) takePing(msg wsMessage, id int) (bool, error) {
	if msg.err != nil {
		return false, msg.err
	}
	if pingSucceeded(msg.data, id) {
		return true, nil
	}
	s.handleInbound(msg.data)
	return false, nil
}

func pingSucceeded(data []byte, id int) bool {
	var msg struct {
		ID      int    `json:"id"`
		Type    string `json:"type"`
		Success bool   `json:"success"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return false
	}
	return msg.Type == "result" && msg.ID == id && msg.Success
}

func (s *Session) handleInbound(data []byte) {
	var msg struct {
		Type  string `json:"type"`
		Event struct {
			EventType string `json:"event_type"`
			Data      struct {
				EntityID string          `json:"entity_id"`
				NewState json.RawMessage `json:"new_state"`
			} `json:"data"`
		} `json:"event"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	if msg.Type != "event" || msg.Event.EventType != "state_changed" {
		return
	}
	s.applyStateChanged(msg.Event.Data.EntityID, msg.Event.Data.NewState)
}

func (s *Session) applyStateChanged(entityID string, raw json.RawMessage) {
	if !plugID.MatchString(entityID) {
		return
	}
	if string(raw) == "null" {
		s.removeEntity(entityID)
		return
	}
	if len(raw) == 0 {
		return
	}
	var body struct {
		State       *string `json:"state"`
		LastUpdated string  `json:"last_updated"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.State == nil || *body.State == "" {
		return
	}
	updated := time.Now()
	compare := false
	if body.LastUpdated != "" {
		ts, err := time.Parse(time.RFC3339Nano, body.LastUpdated)
		if err != nil {
			return
		}
		updated = ts
		compare = true
	}
	s.mu.Lock()
	prev, exists := s.cache[entityID]
	if exists && compare && !updated.After(prev.lastUpdated) {
		s.mu.Unlock()
		return
	}
	if !exists && len(s.cache) >= maxPlugs {
		s.mu.Unlock()
		return
	}
	s.cache[entityID] = cachedEntity{state: storedState(*body.State), lastUpdated: updated}
	s.mu.Unlock()
	s.notify()
}

func (s *Session) removeEntity(entityID string) {
	s.mu.Lock()
	_, ok := s.cache[entityID]
	if ok {
		delete(s.cache, entityID)
	}
	s.mu.Unlock()
	if ok {
		s.notify()
	}
}
