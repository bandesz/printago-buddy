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
	commandBuffer       = 8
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

	ErrUnreachable = errors.New("unreachable")
	ErrNotFound    = errors.New("not found")
	ErrUnavailable = errors.New("unavailable")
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

	cmdMu    sync.Mutex
	commands chan setCommand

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

// Set turns a cached plug on or off and waits for the Home Assistant result.
func (s *Session) Set(ctx context.Context, entityID string, on bool) error {
	if s.Status() != statusUp {
		return ErrUnreachable
	}
	seen, err := s.cachedToggle(entityID)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	if err := s.enqueue(setCommand{
		ctx:      ctx,
		entityID: entityID,
		on:       on,
		seen:     seen,
		done:     done,
	}); err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) openCommands() {
	s.cmdMu.Lock()
	s.commands = make(chan setCommand, commandBuffer)
	s.cmdMu.Unlock()
}

func (s *Session) enqueue(cmd setCommand) error {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	if s.commands == nil {
		return ErrUnreachable
	}
	select {
	case s.commands <- cmd:
		return nil
	default:
		return errors.New("busy")
	}
}

func (s *Session) abandonCommands() {
	s.cmdMu.Lock()
	ch := s.commands
	s.commands = nil
	s.cmdMu.Unlock()
	if ch == nil {
		return
	}
	for {
		select {
		case cmd := <-ch:
			replyCommand(cmd, ErrUnreachable)
		default:
			return
		}
	}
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

// SetPingTimeout sets the deadline for writing a ping and for waiting on its result.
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

	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return expectType(step, conn, "auth_required")
	}); err != nil {
		return false, err
	}
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return writeJSON(step, conn, struct {
			Type        string `json:"type"`
			AccessToken string `json:"access_token"`
		}{Type: "auth", AccessToken: s.token})
	}); err != nil {
		return false, err
	}
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return readAuthResult(step, conn)
	}); err != nil {
		return false, err
	}
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return writeJSON(step, conn, clientCommand{ID: 1, Type: "get_states"})
	}); err != nil {
		return true, err
	}
	var states []entityState
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return readResult(step, conn, 1, &states)
	}); err != nil {
		return true, err
	}
	s.replaceCache(cacheFromStates(states))
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return writeJSON(step, conn, clientCommand{ID: 2, Type: "subscribe_events", EventType: "state_changed"})
	}); err != nil {
		return true, err
	}
	if err := withinDialTimeout(ctx, func(step context.Context) error {
		return readResult(step, conn, 2, nil)
	}); err != nil {
		return true, err
	}
	s.openCommands()
	defer s.abandonCommands()
	s.setStatus(statusUp)
	slog.Info("homeassistant: connected")
	s.notify()
	return true, s.readForever(ctx, conn)
}

func withinDialTimeout(ctx context.Context, fn func(context.Context) error) error {
	step, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	return fn(step)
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
		next[st.EntityID] = cachedEntity{
			state:       storedState(st.State),
			lastUpdated: snapshotTime(st.LastUpdated),
		}
	}
	return next
}

// snapshotTime keeps a parsed Home Assistant time. A missing or unparseable
// value uses the local clock so a later older sample cannot replace a Set.
func snapshotTime(raw string) time.Time {
	if raw != "" {
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts
		}
	}
	return time.Now()
}

type clientCommand struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`
	EventType string `json:"event_type,omitempty"`
}

type serviceCall struct {
	ID      int          `json:"id"`
	Type    string       `json:"type"`
	Domain  string       `json:"domain"`
	Service string       `json:"service"`
	Target  entityTarget `json:"target"`
}

type entityTarget struct {
	EntityID string `json:"entity_id"`
}

type setCommand struct {
	ctx      context.Context
	entityID string
	on       bool
	seen     time.Time
	done     chan error
}

func (s *Session) cachedToggle(entityID string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.cache[entityID]
	if !ok {
		return time.Time{}, ErrNotFound
	}
	if item.state != "on" && item.state != "off" {
		return time.Time{}, ErrUnavailable
	}
	return item.lastUpdated, nil
}

func replyCommand(cmd setCommand, err error) {
	select {
	case cmd.done <- err:
	default:
	}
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
	s.cmdMu.Lock()
	commands := s.commands
	s.cmdMu.Unlock()
	for {
		wake, err := readUntilPing(ctx, incoming, commands, interval)
		if err != nil {
			return err
		}
		switch wake.kind {
		case wakeCommand:
			id := nextID
			nextID++
			if err := s.execSet(ctx, conn, incoming, id, wake.cmd); err != nil {
				return err
			}
		case wakeMessage:
			if wake.msg.err != nil {
				return wake.msg.err
			}
			s.handleInbound(wake.msg.data)
		default:
			id := nextID
			nextID++
			pingCtx, cancelPing := context.WithTimeout(ctx, timeout)
			writeErr := writeJSON(pingCtx, conn, clientCommand{ID: id, Type: "ping"})
			cancelPing()
			if writeErr != nil {
				return writeErr
			}
			if err := s.waitForPing(ctx, incoming, id, timeout); err != nil {
				return err
			}
		}
	}
}

func (s *Session) execSet(ctx context.Context, conn *websocket.Conn, incoming <-chan wsMessage, id int, cmd setCommand) error {
	if err := cmd.ctx.Err(); err != nil {
		replyCommand(cmd, err)
		return nil
	}
	if _, err := s.cachedToggle(cmd.entityID); err != nil {
		replyCommand(cmd, err)
		return nil
	}
	service := "turn_off"
	if cmd.on {
		service = "turn_on"
	}
	if err := writeJSON(cmd.ctx, conn, serviceCall{
		ID:      id,
		Type:    "call_service",
		Domain:  "switch",
		Service: service,
		Target:  entityTarget{EntityID: cmd.entityID},
	}); err != nil {
		if cmd.ctx.Err() != nil && ctx.Err() == nil {
			replyCommand(cmd, cmd.ctx.Err())
			return nil
		}
		replyCommand(cmd, ErrUnreachable)
		return err
	}
	for {
		select {
		case <-cmd.ctx.Done():
			replyCommand(cmd, cmd.ctx.Err())
			return nil
		case <-ctx.Done():
			replyCommand(cmd, ErrUnreachable)
			return ctx.Err()
		case msg := <-incoming:
			if msg.err != nil {
				replyCommand(cmd, ErrUnreachable)
				return msg.err
			}
			if err := cmd.ctx.Err(); err != nil {
				s.handleInbound(msg.data)
				replyCommand(cmd, err)
				return nil
			}
			if s.takeServiceResult(msg.data, id, cmd) {
				return nil
			}
			s.handleInbound(msg.data)
		}
	}
}

func (s *Session) takeServiceResult(data []byte, id int, cmd setCommand) bool {
	var msg struct {
		ID      int    `json:"id"`
		Type    string `json:"type"`
		Success bool   `json:"success"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return false
	}
	if msg.Type != "result" || msg.ID != id {
		return false
	}
	if err := cmd.ctx.Err(); err != nil {
		replyCommand(cmd, err)
		return true
	}
	if !msg.Success {
		replyCommand(cmd, errors.New(msg.Error.Message))
		return true
	}
	changed, err := s.storeServiceSuccess(cmd)
	if changed {
		s.notify()
	}
	replyCommand(cmd, err)
	return true
}

func (s *Session) storeServiceSuccess(cmd setCommand) (bool, error) {
	state := "off"
	if cmd.on {
		state = "on"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.cache[cmd.entityID]
	if !ok {
		return false, ErrNotFound
	}
	if item.state != "on" && item.state != "off" {
		return false, ErrUnavailable
	}
	if !item.lastUpdated.Equal(cmd.seen) {
		return false, nil
	}
	item.state = state
	s.cache[cmd.entityID] = item
	return true, nil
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

const (
	wakeMessage = iota + 1
	wakeCommand
	wakePing
)

type loopWake struct {
	kind int
	msg  wsMessage
	cmd  setCommand
}

func readUntilPing(ctx context.Context, incoming <-chan wsMessage, commands <-chan setCommand, interval time.Duration) (loopWake, error) {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return loopWake{}, ctx.Err()
	case msg := <-incoming:
		return loopWake{kind: wakeMessage, msg: msg}, nil
	case cmd := <-commands:
		return loopWake{kind: wakeCommand, cmd: cmd}, nil
	case <-timer.C:
		select {
		case msg := <-incoming:
			return loopWake{kind: wakeMessage, msg: msg}, nil
		case cmd := <-commands:
			return loopWake{kind: wakeCommand, cmd: cmd}, nil
		default:
			if err := ctx.Err(); err != nil {
				return loopWake{}, err
			}
			return loopWake{kind: wakePing}, nil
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
