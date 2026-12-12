package homeassistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const haAccess = "ha-access-9f3c2a7b"

func TestSessionConnect(t *testing.T) {
	t.Run("loads plugs", func(t *testing.T) {
		logs := captureLogs(t)
		states := []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: "2026-12-12T12:00:00.000000+00:00"},
			{EntityID: "switch.other", State: "off"},
			{EntityID: "light.lamp", State: "on"},
			{EntityID: "switch.gone_plug", State: "unavailable", LastUpdated: "2026-12-12T12:00:00.000000+00:00"},
		}
		for i := 0; i < 254; i++ {
			if i == 1 {
				states = append(states, haEntity{EntityID: "switch.unknown_plug", State: "unknown"})
				continue
			}
			states = append(states, haEntity{EntityID: fmt.Sprintf("switch.e%03d_plug", i), State: "off"})
		}
		states = append(states, haEntity{EntityID: "switch.overflow_plug", State: "on"})

		clientMsgs := make(chan []byte, 3)
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
			clientMsgs <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
			clientMsgs <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, statesResult(t, states))
			clientMsgs <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		})

		entered := make(chan struct{})
		releaseDial := make(chan struct{})
		var deadline time.Time
		var hasDeadline bool
		s := New(srv.URL, haAccess)
		var statusAtChange atomic.Value
		onChangeEntered := make(chan struct{})
		releaseOnChange := make(chan struct{})
		s.SetOnChange(func() {
			statusAtChange.Store(s.Status())
			_ = s.State("switch.a01_p1s_plug")
			close(onChangeEntered)
			<-releaseOnChange
		})
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			if url != srv.URL {
				t.Errorf("dial url = %q, want %q", url, srv.URL)
			}
			deadline, hasDeadline = ctx.Deadline()
			close(entered)
			select {
			case <-releaseDial:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			return websocket.Dial(ctx, url, nil)
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- s.Run(ctx) }()

		select {
		case <-entered:
		case err := <-errCh:
			t.Fatalf("Run returned before dial: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for dial")
		}
		if s.Status() != "connecting" {
			t.Fatalf("Status() before dial finished = %q, want connecting", s.Status())
		}
		select {
		case <-onChangeEntered:
			t.Fatal("OnChange ran before dial finished")
		default:
		}
		if !hasDeadline {
			t.Fatal("dial context has no deadline")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || remaining > 10*time.Second {
			t.Fatalf("dial deadline remaining = %s, want > 0 and at most 10s", remaining)
		}
		close(releaseDial)

		select {
		case <-onChangeEntered:
		case err := <-errCh:
			t.Fatalf("Run returned before OnChange: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for OnChange")
		}
		if got, _ := statusAtChange.Load().(string); got != "up" {
			t.Fatalf("Status() inside OnChange = %q, want up", got)
		}
		if s.Status() != "up" {
			t.Fatalf("Status() = %q, want up", s.Status())
		}
		if got := s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
		if got := s.State("switch.other"); got != "" {
			t.Fatalf("State(switch.other) = %q, want empty", got)
		}
		if got := s.State("light.lamp"); got != "" {
			t.Fatalf("State(light.lamp) = %q, want empty", got)
		}
		if got := s.State("switch.gone_plug"); got != "" {
			t.Fatalf("State(switch.gone_plug) = %q, want empty", got)
		}
		if got := s.State("switch.unknown_plug"); got != "" {
			t.Fatalf("State(switch.unknown_plug) = %q, want empty", got)
		}
		if got := s.State("switch.missing_plug"); got != "" {
			t.Fatalf("State(switch.missing_plug) = %q, want empty", got)
		}
		if got := s.State("switch.e000_plug"); got != "off" {
			t.Fatalf("State(switch.e000_plug) = %q, want off", got)
		}
		if got := s.State("switch.e253_plug"); got != "off" {
			t.Fatalf("State(switch.e253_plug) = %q, want off", got)
		}
		if got := s.State("switch.overflow_plug"); got != "" {
			t.Fatalf("State(switch.overflow_plug) = %q, want empty", got)
		}

		s.mu.Lock()
		gone, goneOK := s.cache["switch.gone_plug"]
		unknown, unknownOK := s.cache["switch.unknown_plug"]
		_, missingOK := s.cache["switch.missing_plug"]
		_, otherOK := s.cache["switch.other"]
		_, lampOK := s.cache["light.lamp"]
		_, overflowOK := s.cache["switch.overflow_plug"]
		stored := s.cache["switch.a01_p1s_plug"]
		s.mu.Unlock()
		if !goneOK || gone.state != "unavailable" {
			t.Fatalf("unavailable entity stored = (%+v, %v), want state unavailable", gone, goneOK)
		}
		if !unknownOK || unknown.state != "unavailable" {
			t.Fatalf("unknown entity stored = (%+v, %v), want state unavailable", unknown, unknownOK)
		}
		if missingOK || otherOK || lampOK || overflowOK {
			t.Fatalf("unexpected cache entries missing=%v other=%v lamp=%v overflow=%v", missingOK, otherOK, lampOK, overflowOK)
		}
		wantUpdated, err := time.Parse(time.RFC3339Nano, "2026-12-12T12:00:00.000000+00:00")
		if err != nil {
			t.Fatal(err)
		}
		if !stored.lastUpdated.Equal(wantUpdated) {
			t.Fatalf("last_updated = %s, want %s", stored.lastUpdated, wantUpdated)
		}

		gotMsgs := [][]byte{<-clientMsgs, <-clientMsgs, <-clientMsgs}
		wantAuth := `{"type":"auth","access_token":"` + haAccess + `"}`
		if string(gotMsgs[0]) != wantAuth {
			t.Fatalf("auth message = %s, want %s", gotMsgs[0], wantAuth)
		}
		if string(gotMsgs[1]) != `{"id":1,"type":"get_states"}` {
			t.Fatalf("get_states message = %s", gotMsgs[1])
		}
		if string(gotMsgs[2]) != `{"id":2,"type":"subscribe_events","event_type":"state_changed"}` {
			t.Fatalf("subscribe message = %s", gotMsgs[2])
		}
		if strings.Contains(logs.String(), haAccess) {
			t.Fatal("log contains the access token")
		}
		if err := s.Set(context.Background(), "switch.a01_p1s_plug", false); err == nil || !strings.Contains(err.Error(), "not implemented") {
			t.Fatalf("Set error = %v, want not implemented", err)
		}

		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
		close(releaseOnChange)
	})

	t.Run("cancel during dial", func(t *testing.T) {
		entered := make(chan struct{})
		changed := make(chan struct{}, 1)
		s := New("ws://ha.example/api/websocket", haAccess)
		s.SetOnChange(func() { changed <- struct{}{} })
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			close(entered)
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- s.Run(ctx) }()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for dial")
		}
		if s.Status() != "connecting" {
			t.Fatalf("Status() = %q, want connecting", s.Status())
		}
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
		select {
		case <-changed:
			t.Fatal("OnChange ran before dial finished")
		default:
		}
	})

	t.Run("dial failure waits without retry", func(t *testing.T) {
		logs := captureLogs(t)
		var dials atomic.Int32
		s := New("ws://ha.example/api/websocket", haAccess)
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			dials.Add(1)
			return nil, nil, errors.New("dial failed")
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- s.Run(ctx) }()

		waitFor(t, 2*time.Second, func() bool { return s.Status() == "down" })
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
		time.Sleep(30 * time.Millisecond)
		if dials.Load() != 1 {
			t.Fatalf("dials after wait = %d, want 1", dials.Load())
		}
		if strings.Contains(logs.String(), haAccess) {
			t.Fatal("log contains the access token")
		}
		select {
		case err := <-errCh:
			t.Fatalf("Run returned before cancel: %v", err)
		default:
		}
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
	})

	t.Run("auth invalid", func(t *testing.T) {
		logs := captureLogs(t)
		authCh := make(chan []byte, 1)
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
			authCh <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"type":"auth_invalid","message":"invalid_token"}`)
			_, _, _ = conn.Read(ctx)
		})
		s := New(srv.URL, haAccess)
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			return websocket.Dial(ctx, url, nil)
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- s.Run(ctx) }()

		waitFor(t, 2*time.Second, func() bool { return s.Status() == "down" })
		auth := <-authCh
		if string(auth) != `{"type":"auth","access_token":"`+haAccess+`"}` {
			t.Fatalf("auth message = %s", auth)
		}
		if s.State("switch.a01_p1s_plug") != "" {
			t.Fatalf("State after auth failure = %q, want empty", s.State("switch.a01_p1s_plug"))
		}
		if strings.Contains(logs.String(), haAccess) {
			t.Fatal("log contains the access token")
		}
		select {
		case err := <-errCh:
			t.Fatalf("Run returned before cancel: %v", err)
		default:
		}
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
	})

	t.Run("large get_states", func(t *testing.T) {
		pad := strings.Repeat("a", 40_000)
		msg := `{"id":1,"type":"result","success":true,"result":[{"entity_id":"switch.a01_p1s_plug","state":"on","attributes":{"pad":"` + pad + `"}}]}`
		if len(msg) <= 32768 {
			t.Fatalf("get_states length = %d, want > 32768", len(msg))
		}
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
			mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
			mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, msg)
			mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		})

		s := New(srv.URL, haAccess)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- s.Run(ctx) }()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			switch s.Status() {
			case "up":
				if got := s.State("switch.a01_p1s_plug"); got != "on" {
					t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
				}
				cancel()
				select {
				case err := <-errCh:
					if err != nil {
						t.Fatalf("Run returned %v, want nil", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("Run did not return after cancel")
				}
				return
			case "down":
				t.Fatalf("Status() = down after get_states of %d bytes, want up", len(msg))
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("Status() = %q, want up", s.Status())
	})
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

func startHAServer(t *testing.T, fn func(*websocket.Conn, context.Context)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		fn(conn, r.Context())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustWrite(t *testing.T, ctx context.Context, conn *websocket.Conn, msg string) {
	t.Helper()
	if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Errorf("write: %v", err)
	}
}

func mustRead(t *testing.T, ctx context.Context, conn *websocket.Conn) []byte {
	t.Helper()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Errorf("read: %v", err)
		return nil
	}
	return data
}

type haEntity struct {
	EntityID    string `json:"entity_id"`
	State       string `json:"state"`
	LastUpdated string `json:"last_updated,omitempty"`
}

func statesResult(t *testing.T, states []haEntity) string {
	t.Helper()
	body, err := json.Marshal(struct {
		ID      int        `json:"id"`
		Type    string     `json:"type"`
		Success bool       `json:"success"`
		Result  []haEntity `json:"result"`
	}{ID: 1, Type: "result", Success: true, Result: states})
	if err != nil {
		t.Fatalf("marshal states: %v", err)
	}
	return string(body)
}

func waitFor(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
