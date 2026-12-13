package homeassistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const (
	haAccess  = "ha-access-9f3c2a7b"
	haT0      = "2026-12-12T12:00:00.000000+00:00"
	haT1      = "2026-12-12T12:00:01.000000+00:00"
	haEarlier = "2026-12-12T11:59:59.000000+00:00"
	haFuture  = "2099-01-01T00:00:00.000000+00:00"
)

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
		wantURL, urlErr := WebSocketURL(srv.URL)
		if urlErr != nil {
			t.Fatalf("WebSocketURL(%q): %v", srv.URL, urlErr)
		}
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			if url != wantURL {
				t.Errorf("dial url = %q, want %q", url, wantURL)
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
		if err := s.Set(context.Background(), "switch.missing_plug", false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Set = %v, want not found", err)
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
		s := New("http://ha.example", haAccess)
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
		s := New("http://ha.example", haAccess)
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

func TestSessionStateChanged(t *testing.T) {
	t.Run("later last_updated", func(t *testing.T) {
		release := make(chan struct{})
		entered := make(chan struct{}, 4)
		p := dialPlugSession(t, []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0},
		}, release, entered)
		t.Cleanup(func() { close(release) })
		<-entered

		p.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("off", haT1)))
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for OnChange")
		}
		if got := p.s.State("switch.a01_p1s_plug"); got != "off" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want off", got)
		}
		gotUpdated, ok := cachedAt(p.s, "switch.a01_p1s_plug")
		if !ok {
			t.Fatal("switch.a01_p1s_plug missing from cache")
		}
		if !gotUpdated.Equal(mustHATime(t, haT1)) {
			t.Fatalf("last_updated = %s, want %s", gotUpdated, haT1)
		}
		if got := p.changes.Load(); got != 2 {
			t.Fatalf("OnChange calls = %d, want 2", got)
		}
	})

	t.Run("equal or earlier last_updated", func(t *testing.T) {
		p := dialPlugSession(t, readyPlugs(haT0), nil, nil)
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("off", haT0)))
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("off", haEarlier)))
		p.send(t, stateChangedEvent("switch.b02_plug", newStateJSON("on", haT1)))
		p.waitApplied(t, "switch.b02_plug", "on", 2)
		if got := p.s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
		if got, ok := cachedAt(p.s, "switch.a01_p1s_plug"); !ok || !got.Equal(mustHATime(t, haT0)) {
			t.Fatalf("last_updated = %s, want %s", got, haT0)
		}
	})

	t.Run("null new_state", func(t *testing.T) {
		p := dialPlugSession(t, []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0},
		}, nil, nil)
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", "null"))
		p.waitCalls(t, 2)
		if got := p.s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		if _, ok := cachedAt(p.s, "switch.a01_p1s_plug"); ok {
			t.Fatal("switch.a01_p1s_plug still cached")
		}
	})

	t.Run("ignores non-matching ids", func(t *testing.T) {
		p := dialPlugSession(t, []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0},
		}, nil, nil)
		p.send(t, stateChangedEvent("light.lamp", newStateJSON("on", haT1)))
		p.send(t, stateChangedEvent("switch.noplug", newStateJSON("off", haT1)))
		p.send(t, stateChangedEvent("switch.b02_plug", newStateJSON("on", haT1)))
		p.waitApplied(t, "switch.b02_plug", "on", 2)
		p.s.mu.Lock()
		_, lamp := p.s.cache["light.lamp"]
		_, noplug := p.s.cache["switch.noplug"]
		p.s.mu.Unlock()
		if lamp || noplug {
			t.Fatalf("non-matching cache entries lamp=%v noplug=%v", lamp, noplug)
		}
		if got := p.s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
	})

	t.Run("missing last_updated", func(t *testing.T) {
		p := dialPlugSession(t, []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haFuture},
		}, nil, nil)
		before := time.Now().Add(-time.Second)
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", `{"state":"off"}`))
		p.waitApplied(t, "switch.a01_p1s_plug", "off", 2)
		after := time.Now().Add(time.Second)
		got, ok := cachedAt(p.s, "switch.a01_p1s_plug")
		if !ok {
			t.Fatal("switch.a01_p1s_plug missing from cache")
		}
		if got.Before(before) || got.After(after) {
			t.Fatalf("last_updated = %s, want a time during the test", got)
		}
	})

	t.Run("missing state", func(t *testing.T) {
		p := dialPlugSession(t, readyPlugs(haT0), nil, nil)
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", `{"last_updated":"`+haT1+`"}`))
		p.send(t, stateChangedEvent("switch.b02_plug", newStateJSON("on", haT1)))
		p.waitApplied(t, "switch.b02_plug", "on", 2)
		if got := p.s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
		if got, ok := cachedAt(p.s, "switch.a01_p1s_plug"); !ok || !got.Equal(mustHATime(t, haT0)) {
			t.Fatalf("last_updated = %s, want %s", got, haT0)
		}
	})

	t.Run("other state is unavailable", func(t *testing.T) {
		p := dialPlugSession(t, []haEntity{
			{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0},
		}, nil, nil)
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("unknown", haT1)))
		p.waitCalls(t, 2)
		if got := p.s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		p.s.mu.Lock()
		item, ok := p.s.cache["switch.a01_p1s_plug"]
		p.s.mu.Unlock()
		if !ok || item.state != "unavailable" {
			t.Fatalf("stored = (%+v, %v), want state unavailable", item, ok)
		}
		if !item.lastUpdated.Equal(mustHATime(t, haT1)) {
			t.Fatalf("last_updated = %s, want %s", item.lastUpdated, haT1)
		}
	})

	t.Run("full cache ignores a new id", func(t *testing.T) {
		states := make([]haEntity, 0, maxPlugs)
		states = append(states, haEntity{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0})
		for i := 0; i < maxPlugs-1; i++ {
			states = append(states, haEntity{EntityID: fmt.Sprintf("switch.e%03d_plug", i), State: "off", LastUpdated: haT0})
		}
		p := dialPlugSession(t, states, nil, nil)
		p.send(t, stateChangedEvent("switch.overflow_plug", newStateJSON("on", haT1)))
		p.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("off", haT1)))
		p.waitApplied(t, "switch.a01_p1s_plug", "off", 2)
		if got, ok := cachedAt(p.s, "switch.a01_p1s_plug"); !ok || !got.Equal(mustHATime(t, haT1)) {
			t.Fatalf("last_updated = %s, want %s", got, haT1)
		}
		if _, ok := cachedAt(p.s, "switch.overflow_plug"); ok {
			t.Fatal("switch.overflow_plug entered a full cache")
		}
		p.s.mu.Lock()
		n := len(p.s.cache)
		p.s.mu.Unlock()
		if n != maxPlugs {
			t.Fatalf("cache len = %d, want %d", n, maxPlugs)
		}
	})
}

func TestSessionPing(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		s := New("ws://ha.example/api/websocket", haAccess)
		if s.pingInterval != 30*time.Second {
			t.Fatalf("ping interval = %s, want 30s", s.pingInterval)
		}
		if s.pingTimeout != 10*time.Second {
			t.Fatalf("ping timeout = %s, want 10s", s.pingTimeout)
		}
	})

	t.Run("timeout clears the cache", func(t *testing.T) {
		rig := dialPingRig(t, 50*time.Millisecond, 50*time.Millisecond)
		msg := recvWithin(t, rig.msgs, 2*time.Second)
		if string(msg) != `{"id":3,"type":"ping"}` {
			t.Fatalf("ping = %s, want {\"id\":3,\"type\":\"ping\"}", msg)
		}
		select {
		case <-rig.dropped:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for ping timeout")
		}
		if got := rig.s.Status(); got != "down" {
			t.Fatalf("Status() = %q, want down", got)
		}
		if got := rig.s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		select {
		case <-rig.closed:
		case <-time.After(2 * time.Second):
			t.Fatal("socket was not closed after the ping timeout")
		}
		time.Sleep(150 * time.Millisecond)
		if got := rig.dials.Load(); got != 1 {
			t.Fatalf("dials = %d, want 1", got)
		}
		select {
		case err := <-rig.errCh:
			t.Fatalf("Run returned before cancel: %v", err)
		default:
		}
	})

	t.Run("inbound message postpones the next ping", func(t *testing.T) {
		const interval = 500 * time.Millisecond
		rig := dialPingRig(t, interval, 2*time.Second)
		upAt := time.Now()

		time.Sleep(200 * time.Millisecond)
		rig.send(t, stateChangedEvent("switch.a01_p1s_plug", newStateJSON("off", haT1)))
		waitFor(t, 2*time.Second, func() bool { return rig.s.State("switch.a01_p1s_plug") == "off" })
		if remain := 600*time.Millisecond - time.Since(upAt); remain > 0 {
			time.Sleep(remain)
		}
		select {
		case early := <-rig.msgs:
			t.Fatalf("ping %s arrived %s after up, before the event postponed it", early, time.Since(upAt))
		default:
		}

		msg := recvWithin(t, rig.msgs, interval+time.Second)
		if string(msg) != `{"id":3,"type":"ping"}` {
			t.Fatalf("ping = %s, want {\"id\":3,\"type\":\"ping\"}", msg)
		}
		if elapsed := time.Since(upAt); elapsed < 620*time.Millisecond {
			t.Fatalf("ping after %s, want at least 620ms", elapsed)
		}

		time.Sleep(250 * time.Millisecond)
		rig.send(t, `{"id":3,"type":"result","success":true}`)
		sentResult := time.Now()
		time.Sleep(350 * time.Millisecond)
		select {
		case early := <-rig.msgs:
			t.Fatalf("ping %s arrived %s after the result, want the result to postpone it", early, time.Since(sentResult))
		default:
		}
		msg = recvWithin(t, rig.msgs, interval+time.Second)
		if string(msg) != `{"id":4,"type":"ping"}` {
			t.Fatalf("ping = %s, want {\"id\":4,\"type\":\"ping\"}", msg)
		}
		if elapsed := time.Since(sentResult); elapsed < 420*time.Millisecond {
			t.Fatalf("ping %s after the result, want at least 420ms", elapsed)
		}
	})

	t.Run("blocked ping write drops the session", func(t *testing.T) {
		const (
			interval = 40 * time.Millisecond
			timeout  = 80 * time.Millisecond
			delay    = 40 * time.Millisecond
		)
		stop := make(chan struct{})
		var stopOnce sync.Once
		finish := func() { stopOnce.Do(func() { close(stop) }) }
		t.Cleanup(finish)

		states := statesResult(t, []haEntity{{
			EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0,
		}})
		s := New("http://ha.example", haAccess)
		s.SetPingInterval(interval)
		s.SetPingTimeout(timeout)
		s.SetReconnectDelays([]time.Duration{delay})

		var changes atomic.Int32
		s.SetOnChange(func() { changes.Add(1) })

		type retrySnap struct {
			status string
			state  string
		}
		second := make(chan retrySnap, 1)
		var dials atomic.Int32
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			if dials.Add(1) == 1 {
				return dialPipe(ctx, url, func(conn *websocket.Conn) {
					holdAfterHandshake(conn, states, stop)
				})
			}
			second <- retrySnap{status: s.Status(), state: s.State("switch.a01_p1s_plug")}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})

		errCh := startSession(t, s)
		waitFor(t, 2*time.Second, func() bool { return s.Status() == "up" && changes.Load() >= 1 })
		if got := s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
		upAt := time.Now()

		var snap retrySnap
		select {
		case snap = <-second:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for reconnect after a blocked ping write, status %q", s.Status())
		}
		if snap.status != "down" {
			t.Fatalf("Status() at reconnect = %q, want down", snap.status)
		}
		if snap.state != "" {
			t.Fatalf("State at reconnect = %q, want empty", snap.state)
		}
		if gap := time.Since(upAt); gap < delay {
			t.Fatalf("reconnect after %s, want the %s delay after the ping write failed", gap, delay)
		}
		waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 2 })
		if got := s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		time.Sleep(delay)
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2", got)
		}
		assertRunning(t, errCh)
	})
}

func TestSessionReconnect(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		s := New("http://ha.local:8123", haAccess)
		want := []time.Duration{
			time.Second,
			2 * time.Second,
			4 * time.Second,
			8 * time.Second,
			16 * time.Second,
			30 * time.Second,
		}
		if len(s.reconnectDelays) != len(want) {
			t.Fatalf("reconnect delays = %v, want %v", s.reconnectDelays, want)
		}
		for i := range want {
			if s.reconnectDelays[i] != want[i] {
				t.Fatalf("reconnect delays = %v, want %v", s.reconnectDelays, want)
			}
		}
	})

	t.Run("auth invalid", func(t *testing.T) {
		logs := captureLogs(t)
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			rejectAuth(t, ctx, conn)
		})
		s := New(srv.URL, haAccess)
		s.mu.Lock()
		s.cache["switch.a01_p1s_plug"] = cachedEntity{state: "on", lastUpdated: mustHATime(t, haT0)}
		s.mu.Unlock()
		s.SetReconnectDelays([]time.Duration{time.Millisecond})

		var dials atomic.Int32
		secondStatus := make(chan string, 1)
		var firstDone atomic.Int64
		var secondStart atomic.Int64
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			n := dials.Add(1)
			if n == 1 {
				conn, resp, err := websocket.Dial(ctx, url, nil)
				firstDone.Store(time.Now().UnixNano())
				return conn, resp, err
			}
			secondStart.Store(time.Now().UnixNano())
			secondStatus <- s.Status()
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})

		errCh := startSession(t, s)
		waitFor(t, 2*time.Second, func() bool { return s.Status() == "down" })
		if got := s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		s.mu.Lock()
		n := len(s.cache)
		s.mu.Unlock()
		if n != 0 {
			t.Fatalf("cache len = %d, want 0", n)
		}
		assertRunning(t, errCh)

		var status string
		select {
		case status = <-secondStatus:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the second dial")
		}
		if status != "down" {
			t.Fatalf("Status() at second dial = %q, want down", status)
		}
		gap := time.Duration(secondStart.Load() - firstDone.Load())
		if gap < time.Millisecond {
			t.Fatalf("second dial after %s, want at least 1ms", gap)
		}
		if gap > 500*time.Millisecond {
			t.Fatalf("second dial after %s, want the 1ms delay", gap)
		}
		if strings.Contains(logs.String(), haAccess) {
			t.Fatal("log contains the access token")
		}
		assertRunning(t, errCh)
	})

	t.Run("backs off and stays at the last delay", func(t *testing.T) {
		short := 40 * time.Millisecond
		last := 250 * time.Millisecond
		s := New("http://ha.example", haAccess)
		s.SetReconnectDelays([]time.Duration{short, short, last})

		var mu sync.Mutex
		var times []time.Time
		var statuses []string
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			mu.Lock()
			times = append(times, time.Now())
			statuses = append(statuses, s.Status())
			mu.Unlock()
			return nil, nil, errors.New("dial failed")
		})

		startSession(t, s)
		waitFor(t, 2*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(times) >= 5
		})
		mu.Lock()
		gotTimes := append([]time.Time(nil), times[:5]...)
		gotStatus := append([]string(nil), statuses[:5]...)
		mu.Unlock()

		if gotStatus[0] != "connecting" {
			t.Fatalf("status at first dial = %q, want connecting", gotStatus[0])
		}
		for i := 1; i < len(gotStatus); i++ {
			if gotStatus[i] != "down" {
				t.Fatalf("status at dial %d = %q, want down", i+1, gotStatus[i])
			}
		}
		gaps := []time.Duration{
			gotTimes[1].Sub(gotTimes[0]),
			gotTimes[2].Sub(gotTimes[1]),
			gotTimes[3].Sub(gotTimes[2]),
			gotTimes[4].Sub(gotTimes[3]),
		}
		want := []time.Duration{short, short, last, last}
		for i, gap := range gaps {
			if gap < want[i] {
				t.Fatalf("gap %d = %s, want at least %s", i+1, gap, want[i])
			}
			ceiling := want[i] + 150*time.Millisecond
			if gap > ceiling {
				t.Fatalf("gap %d = %s, want at most %s", i+1, gap, ceiling)
			}
		}
	})

	t.Run("success resets the delay", func(t *testing.T) {
		first := 50 * time.Millisecond
		later := 350 * time.Millisecond
		release := make(chan struct{})
		var closeRelease sync.Once
		finish := func() { closeRelease.Do(func() { close(release) }) }
		t.Cleanup(finish)

		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			completeHandshake(t, ctx, conn, "on")
			<-release
		})
		s := New(srv.URL, haAccess)
		s.SetReconnectDelays([]time.Duration{first, later})

		var dials atomic.Int32
		var firstDial atomic.Int64
		var secondDial atomic.Int64
		type redial struct {
			status  string
			readers int
		}
		thirdDial := make(chan redial, 1)
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			n := dials.Add(1)
			switch n {
			case 1:
				firstDial.Store(time.Now().UnixNano())
				return nil, nil, errors.New("dial failed")
			case 2:
				secondDial.Store(time.Now().UnixNano())
				return websocket.Dial(ctx, url, nil)
			default:
				thirdDial <- redial{status: s.Status(), readers: socketReaders()}
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
		})

		errCh := startSession(t, s)
		waitFor(t, 2*time.Second, func() bool { return s.Status() == "up" })
		if got := s.State("switch.a01_p1s_plug"); got != "on" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
		}
		if gap := time.Duration(secondDial.Load() - firstDial.Load()); gap < first || gap > first+200*time.Millisecond {
			t.Fatalf("retry after the first failure took %s, want about %s", gap, first)
		}
		dropped := time.Now()
		finish()
		var snap redial
		select {
		case snap = <-thirdDial:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the dial after the drop")
		}
		gap := time.Duration(time.Since(dropped))
		if gap < first {
			t.Fatalf("dial after a recovered session took %s, want at least %s", gap, first)
		}
		if gap >= later {
			t.Fatalf("dial after a recovered session took %s, want the first delay %s again", gap, first)
		}
		if snap.status != "down" {
			t.Fatalf("Status() at the dial after the drop = %q, want down", snap.status)
		}
		if got := s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State after the drop = %q, want empty", got)
		}
		if snap.readers != 0 {
			t.Fatalf("read goroutines at the next dial = %d, want 0", snap.readers)
		}
		assertRunning(t, errCh)
	})

	t.Run("rejected url", func(t *testing.T) {
		logs := captureLogs(t)
		s := New("ftp://ha.local", haAccess)
		s.SetReconnectDelays([]time.Duration{40 * time.Millisecond})
		var dials atomic.Int32
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			dials.Add(1)
			return nil, nil, errors.New("dialed a rejected url")
		})
		var changes atomic.Int32
		s.SetOnChange(func() { changes.Add(1) })

		errCh := startSession(t, s)
		waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 2 && s.Status() == "down" })
		time.Sleep(50 * time.Millisecond)
		if got := changes.Load(); got > 6 {
			t.Fatalf("OnChange calls = %d, want a delayed retry", got)
		}
		if got := dials.Load(); got != 0 {
			t.Fatalf("dials = %d, want 0", got)
		}
		if got := s.Status(); got != "down" {
			t.Fatalf("Status() = %q, want down", got)
		}
		if strings.Contains(logs.String(), haAccess) {
			t.Fatal("log contains the access token")
		}
		assertRunning(t, errCh)
	})

	t.Run("silent handshake retries", func(t *testing.T) {
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			<-ctx.Done()
		})
		s := New(srv.URL, haAccess)
		s.mu.Lock()
		s.cache["switch.a01_p1s_plug"] = cachedEntity{state: "on", lastUpdated: mustHATime(t, haT0)}
		s.mu.Unlock()
		s.SetReconnectDelays([]time.Duration{time.Millisecond})

		var changes atomic.Int32
		s.SetOnChange(func() { changes.Add(1) })

		var dials atomic.Int32
		var started atomic.Int64
		type retrySnap struct {
			status string
			cached int
		}
		second := make(chan retrySnap, 1)
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			n := dials.Add(1)
			if n == 1 {
				conn, resp, err := websocket.Dial(ctx, url, nil)
				started.Store(time.Now().UnixNano())
				return conn, resp, err
			}
			s.mu.Lock()
			cached := len(s.cache)
			s.mu.Unlock()
			second <- retrySnap{status: s.Status(), cached: cached}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})

		errCh := startSession(t, s)
		var snap retrySnap
		select {
		case snap = <-second:
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for the second dial")
		}
		gap := time.Duration(time.Now().UnixNano() - started.Load())
		if gap < 9*time.Second || gap > 15*time.Second {
			t.Fatalf("second dial after %s, want the 10s handshake deadline", gap)
		}
		if snap.status != "down" {
			t.Fatalf("Status() at second dial = %q, want down", snap.status)
		}
		if snap.cached != 0 {
			t.Fatalf("cache len at second dial = %d, want 0", snap.cached)
		}
		if got := s.State("switch.a01_p1s_plug"); got != "" {
			t.Fatalf("State(switch.a01_p1s_plug) = %q, want empty", got)
		}
		waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 1 })
		time.Sleep(100 * time.Millisecond)
		if got := changes.Load(); got != 1 {
			t.Fatalf("OnChange calls = %d, want 1", got)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("dials = %d, want 2", got)
		}
		assertRunning(t, errCh)
	})
}

func TestSessionSet(t *testing.T) {
	const plug = "switch.a01_p1s_plug"

	t.Run("turn on", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, false, false)
		before, ok := p.updated(plug)
		if !ok {
			t.Fatal("plug missing from cache")
		}

		if err := p.s.Set(context.Background(), plug, true); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if got := p.state(plug); got != "on" {
			t.Fatalf("State(%s) = %q, want on", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(before) {
			t.Fatalf("last_updated = %s, want %s", after, before)
		}
		msg := recvWithin(t, p.msgs, 2*time.Second)
		want := wantService(3, "turn_on", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}
		waitFor(t, 2*time.Second, func() bool { return p.changes.Load() >= 2 })
		time.Sleep(100 * time.Millisecond)
		if got := p.changes.Load(); got != 2 {
			t.Fatalf("OnChange calls = %d, want 2", got)
		}
	})

	t.Run("turn off", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "on", LastUpdated: haT0,
		}}, false, false)
		before, ok := p.updated(plug)
		if !ok {
			t.Fatal("plug missing from cache")
		}

		if err := p.s.Set(context.Background(), plug, false); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if got := p.state(plug); got != "off" {
			t.Fatalf("State(%s) = %q, want off", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(before) {
			t.Fatalf("last_updated = %s, want %s", after, before)
		}
		msg := recvWithin(t, p.msgs, 2*time.Second)
		want := wantService(3, "turn_off", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}
	})

	t.Run("older state_changed keeps the write", func(t *testing.T) {
		p := startSetSession(t, []haEntity{
			{EntityID: plug, State: "off", LastUpdated: haT0},
			{EntityID: "switch.b02_plug", State: "off", LastUpdated: haT0},
		}, false, false)
		before, ok := p.updated(plug)
		if !ok {
			t.Fatal("plug missing from cache")
		}
		if err := p.s.Set(context.Background(), plug, true); err != nil {
			t.Fatalf("Set: %v", err)
		}
		p.send(t, stateChangedEvent(plug, newStateJSON("off", haEarlier)))
		p.send(t, stateChangedEvent("switch.b02_plug", newStateJSON("on", haT1)))
		waitFor(t, 2*time.Second, func() bool { return p.state("switch.b02_plug") == "on" })
		if got := p.state(plug); got != "on" {
			t.Fatalf("State(%s) = %q, want on", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(before) {
			t.Fatalf("last_updated = %s, want %s", after, before)
		}
	})

	t.Run("snapshot without a usable time keeps the write", func(t *testing.T) {
		floor := time.Now().Add(-time.Second)
		p := startSetSession(t, []haEntity{
			{EntityID: plug, State: "off"},
			{EntityID: "switch.b02_plug", State: "off", LastUpdated: "not-a-time"},
		}, false, false)
		for _, id := range []string{plug, "switch.b02_plug"} {
			got, ok := p.updated(id)
			if !ok || !got.After(floor) {
				t.Fatalf("last_updated(%s) = %s, want a local time after %s", id, got, floor)
			}
		}
		before, _ := p.updated(plug)
		if err := p.s.Set(context.Background(), plug, true); err != nil {
			t.Fatalf("Set: %v", err)
		}
		p.send(t, stateChangedEvent(plug, newStateJSON("off", "2020-01-01T00:00:00Z")))
		p.send(t, stateChangedEvent("switch.b02_plug", newStateJSON("on", haFuture)))
		waitFor(t, 2*time.Second, func() bool { return p.state("switch.b02_plug") == "on" })
		if got := p.state(plug); got != "on" {
			t.Fatalf("State(%s) = %q, want on", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(before) {
			t.Fatalf("last_updated = %s, want %s", after, before)
		}
		p.send(t, stateChangedEvent(plug, newStateJSON("off", "2099-01-01T00:00:00Z")))
		waitFor(t, 2*time.Second, func() bool { return p.state(plug) == "off" })
	})

	t.Run("connecting", func(t *testing.T) {
		release := make(chan struct{})
		var once sync.Once
		finish := func() { once.Do(func() { close(release) }) }
		seen := make(chan []byte, 8)
		ready := make(chan struct{})
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
			seen <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
			close(ready)
			<-release
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				seen <- append([]byte(nil), data...)
			}
		})
		s := New(srv.URL, haAccess)
		var dials atomic.Int32
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			dials.Add(1)
			return websocket.Dial(ctx, url, nil)
		})
		errCh := startSession(t, s)
		t.Cleanup(finish)

		select {
		case <-ready:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the handshake")
		}
		if got := s.Status(); got != "connecting" {
			t.Fatalf("Status() = %q, want connecting", got)
		}
		err := s.Set(context.Background(), plug, true)
		if !errors.Is(err, ErrUnreachable) {
			t.Fatalf("Set = %v, want unreachable", err)
		}
		finish()
		deadline := time.After(2 * time.Second)
		sawStates := false
		for !sawStates {
			select {
			case msg := <-seen:
				if bytes.Contains(msg, []byte(`"call_service"`)) {
					t.Fatalf("sent %s", msg)
				}
				if bytes.Contains(msg, []byte(`"get_states"`)) {
					sawStates = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for get_states")
			}
		}
		assertNoService(t, seen)
		if got := dials.Load(); got != 1 {
			t.Fatalf("dials = %d, want 1", got)
		}
		assertRunning(t, errCh)
	})

	t.Run("down", func(t *testing.T) {
		seen := make(chan []byte, 8)
		srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
			mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
			seen <- mustRead(t, ctx, conn)
			mustWrite(t, ctx, conn, `{"type":"auth_invalid","message":"invalid_token"}`)
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				seen <- append([]byte(nil), data...)
			}
		})
		s := New(srv.URL, haAccess)
		s.SetReconnectDelays([]time.Duration{time.Hour})
		var dials atomic.Int32
		s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
			dials.Add(1)
			return websocket.Dial(ctx, url, nil)
		})
		errCh := startSession(t, s)
		waitFor(t, 2*time.Second, func() bool { return s.Status() == "down" })

		err := s.Set(context.Background(), plug, true)
		if !errors.Is(err, ErrUnreachable) {
			t.Fatalf("Set = %v, want unreachable", err)
		}
		assertNoService(t, seen)
		if got := dials.Load(); got != 1 {
			t.Fatalf("dials = %d, want 1", got)
		}
		assertRunning(t, errCh)
	})

	t.Run("missing", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, false, false)
		err := p.s.Set(context.Background(), "switch.missing_plug", true)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("Set = %v, want not found", err)
		}
		assertQuiet(t, p.msgs)
	})

	t.Run("unavailable", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "unavailable", LastUpdated: haT0,
		}}, false, false)
		if got := p.state(plug); got != "" {
			t.Fatalf("State(%s) = %q, want empty", plug, got)
		}
		err := p.s.Set(context.Background(), plug, true)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Set = %v, want unavailable", err)
		}
		assertQuiet(t, p.msgs)
	})

	t.Run("full channel", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, true, false)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		first := make(chan error, 1)
		go func() { first <- p.s.Set(ctx, plug, true) }()
		var msg []byte
		select {
		case msg = <-p.msgs:
		case err := <-first:
			t.Fatalf("Set returned %v before call_service", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for call_service")
		}
		want := wantService(3, "turn_on", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}

		errCh := make(chan error, 9)
		for range 9 {
			go func() { errCh <- p.s.Set(ctx, plug, true) }()
		}
		select {
		case err := <-errCh:
			if err == nil || err.Error() != "busy" {
				t.Fatalf("Set = %v, want busy", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for busy")
		}
		select {
		case extra := <-p.msgs:
			t.Fatalf("wrote %s while the queue was full", extra)
		case <-time.After(100 * time.Millisecond):
		}
		if got := p.state(plug); got != "off" {
			t.Fatalf("State(%s) = %q, want off", plug, got)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, false, true)
		before, ok := p.updated(plug)
		if !ok {
			t.Fatal("plug missing from cache")
		}
		err := p.s.Set(context.Background(), plug, true)
		if err == nil || err.Error() != "nope" {
			t.Fatalf("Set = %v, want nope", err)
		}
		if got := p.state(plug); got != "off" {
			t.Fatalf("State(%s) = %q, want off", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(before) {
			t.Fatalf("last_updated = %s, want %s", after, before)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, true, false)
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- p.s.Set(ctx, plug, true) }()

		select {
		case msg := <-p.msgs:
			if !bytes.Contains(msg, []byte(`"call_service"`)) {
				t.Fatalf("call = %s, want call_service", msg)
			}
		case err := <-errCh:
			t.Fatalf("Set returned %v before the server saw call_service", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for call_service")
		}
		cancel()
		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Set = %v, want canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("Set did not return after cancel")
		}
		if got := p.state(plug); got != "off" {
			t.Fatalf("State(%s) = %q, want off", plug, got)
		}
	})

	t.Run("success leaves a removed plug out", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, true, false)
		errCh := make(chan error, 1)
		go func() { errCh <- p.s.Set(context.Background(), plug, true) }()

		msg := recvWithin(t, p.msgs, 2*time.Second)
		want := wantService(3, "turn_on", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}
		p.send(t, stateChangedEvent(plug, "null"))
		waitFor(t, 2*time.Second, func() bool {
			_, ok := cachedAt(p.s, plug)
			return !ok
		})
		p.send(t, `{"id":3,"type":"result","success":true}`)

		select {
		case err := <-errCh:
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("Set = %v, want not found", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Set")
		}
		if got := p.state(plug); got != "" {
			t.Fatalf("State(%s) = %q, want empty", plug, got)
		}
		if _, ok := cachedAt(p.s, plug); ok {
			t.Fatal("removed plug is still in the cache")
		}
	})

	t.Run("success leaves a newer sample", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, true, false)
		errCh := make(chan error, 1)
		go func() { errCh <- p.s.Set(context.Background(), plug, true) }()

		msg := recvWithin(t, p.msgs, 2*time.Second)
		want := wantService(3, "turn_on", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}
		p.send(t, stateChangedEvent(plug, newStateJSON("off", haT1)))
		wantUpdated := mustHATime(t, haT1)
		waitFor(t, 2*time.Second, func() bool {
			got, ok := p.updated(plug)
			return ok && got.Equal(wantUpdated)
		})
		p.send(t, `{"id":3,"type":"result","success":true}`)

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Set = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Set")
		}
		if got := p.state(plug); got != "off" {
			t.Fatalf("State(%s) = %q, want off", plug, got)
		}
		after, ok := p.updated(plug)
		if !ok || !after.Equal(wantUpdated) {
			t.Fatalf("last_updated = %s, want %s", after, wantUpdated)
		}
	})

	t.Run("success leaves an unavailable plug", func(t *testing.T) {
		p := startSetSession(t, []haEntity{{
			EntityID: plug, State: "off", LastUpdated: haT0,
		}}, true, false)
		errCh := make(chan error, 1)
		go func() { errCh <- p.s.Set(context.Background(), plug, true) }()

		msg := recvWithin(t, p.msgs, 2*time.Second)
		want := wantService(3, "turn_on", plug)
		if string(msg) != want {
			t.Fatalf("call = %s, want %s", msg, want)
		}
		p.send(t, stateChangedEvent(plug, newStateJSON("unavailable", haT1)))
		waitFor(t, 2*time.Second, func() bool { return p.state(plug) == "" && cacheState(p.s, plug) == "unavailable" })
		p.send(t, `{"id":3,"type":"result","success":true}`)

		select {
		case err := <-errCh:
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("Set = %v, want unavailable", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Set")
		}
		if got := p.state(plug); got != "" {
			t.Fatalf("State(%s) = %q, want empty", plug, got)
		}
		if got := cacheState(p.s, plug); got != "unavailable" {
			t.Fatalf("stored state = %q, want unavailable", got)
		}
		after, ok := p.updated(plug)
		wantUpdated := mustHATime(t, haT1)
		if !ok || !after.Equal(wantUpdated) {
			t.Fatalf("last_updated = %s, want %s", after, wantUpdated)
		}
	})

	t.Run("gone before call_service", func(t *testing.T) {
		assertExecSetSkips(t, plug, func(s *Session) {
			s.mu.Lock()
			delete(s.cache, plug)
			s.mu.Unlock()
		}, ErrNotFound)
	})

	t.Run("unavailable before call_service", func(t *testing.T) {
		assertExecSetSkips(t, plug, func(s *Session) {
			s.mu.Lock()
			s.cache[plug] = cachedEntity{state: "unavailable", lastUpdated: mustHATime(t, haT0)}
			s.mu.Unlock()
		}, ErrUnavailable)
	})
}

func assertExecSetSkips(t *testing.T, entityID string, prepare func(*Session), want error) {
	t.Helper()
	seen := make(chan []byte, 4)
	conn := dialClient(t, func(conn *websocket.Conn, ctx context.Context) {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			select {
			case seen <- append([]byte(nil), data...):
			case <-ctx.Done():
				return
			}
		}
	})
	s := New("http://ha.local", haAccess)
	s.mu.Lock()
	s.cache[entityID] = cachedEntity{state: "off", lastUpdated: mustHATime(t, haT0)}
	s.mu.Unlock()
	prepare(s)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_ = s.execSet(ctx, conn, make(chan wsMessage), 3, setCommand{
			ctx:      ctx,
			entityID: entityID,
			on:       true,
			done:     done,
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("Set = %v, want %v", err, want)
		}
	case msg := <-seen:
		t.Fatalf("sent %s", msg)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Set")
	}
	select {
	case msg := <-seen:
		t.Fatalf("sent %s", msg)
	default:
	}
}

func dialClient(t *testing.T, fn func(*websocket.Conn, context.Context)) *websocket.Conn {
	t.Helper()
	srv := startHAServer(t, fn)
	socketURL, err := WebSocketURL(srv.URL)
	if err != nil {
		t.Fatalf("WebSocketURL: %v", err)
	}
	conn, _, err := websocket.Dial(context.Background(), socketURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func cacheState(s *Session, entityID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cache[entityID].state
}

func startSession(t *testing.T, s *Session) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("Run did not return after cancel")
		}
	})
	return errCh
}

func assertRunning(t *testing.T, errCh <-chan error) {
	t.Helper()
	select {
	case err := <-errCh:
		t.Fatalf("Run returned before cancel: %v", err)
	default:
	}
}

func socketReaders() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "readSocket(")
}

func rejectAuth(t *testing.T, ctx context.Context, conn *websocket.Conn) {
	t.Helper()
	mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
	mustRead(t, ctx, conn)
	mustWrite(t, ctx, conn, `{"type":"auth_invalid","message":"invalid_token"}`)
	_, _, _ = conn.Read(ctx)
}

func completeHandshake(t *testing.T, ctx context.Context, conn *websocket.Conn, state string) {
	t.Helper()
	mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
	mustRead(t, ctx, conn)
	mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
	mustRead(t, ctx, conn)
	mustWrite(t, ctx, conn, statesResult(t, []haEntity{{
		EntityID: "switch.a01_p1s_plug", State: state, LastUpdated: haT0,
	}}))
	mustRead(t, ctx, conn)
	mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
}

type pingRig struct {
	s       *Session
	msgs    <-chan []byte
	send    func(t *testing.T, msg string)
	dropped <-chan struct{}
	closed  <-chan struct{}
	errCh   <-chan error
	dials   *atomic.Int32
}

func dialPingRig(t *testing.T, interval, timeout time.Duration) *pingRig {
	t.Helper()
	clientMsgs := make(chan []byte, 8)
	toClient := make(chan string, 4)
	closed := make(chan struct{})
	var dials atomic.Int32
	srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
		mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, statesResult(t, []haEntity{{
			EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: haT0,
		}}))
		mustRead(t, ctx, conn)
		go func() {
			defer close(closed)
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				select {
				case clientMsgs <- data:
				case <-ctx.Done():
					return
				}
			}
		}()
		mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-toClient:
				mustWrite(t, ctx, conn, msg)
			}
		}
	})

	dropped := make(chan struct{}, 1)
	var changes atomic.Int32
	s := New(srv.URL, haAccess)
	s.SetPingInterval(interval)
	s.SetPingTimeout(timeout)
	s.SetOnChange(func() {
		if !s.mu.TryLock() {
			t.Errorf("OnChange ran while the cache lock was held")
		} else {
			s.mu.Unlock()
		}
		changes.Add(1)
		if s.Status() == "down" && s.State("switch.a01_p1s_plug") == "" {
			select {
			case dropped <- struct{}{}:
			default:
			}
		}
	})
	s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
		dials.Add(1)
		return websocket.Dial(ctx, url, nil)
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("Run did not return after cancel")
		}
	})
	waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 1 && s.Status() == "up" })
	if got := s.State("switch.a01_p1s_plug"); got != "on" {
		t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
	}
	return &pingRig{
		s:    s,
		msgs: clientMsgs,
		send: func(t *testing.T, msg string) {
			t.Helper()
			select {
			case toClient <- msg:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out sending to the socket")
			}
		},
		dropped: dropped,
		closed:  closed,
		errCh:   errCh,
		dials:   &dials,
	}
}

func recvWithin(t *testing.T, msgs <-chan []byte, d time.Duration) []byte {
	t.Helper()
	select {
	case msg := <-msgs:
		return msg
	case <-time.After(d):
		t.Fatal("timed out waiting for a client message")
		return nil
	}
}

type plugSession struct {
	s       *Session
	changes *atomic.Int32
	send    func(t *testing.T, msg string)
}

func readyPlugs(updated string) []haEntity {
	return []haEntity{
		{EntityID: "switch.a01_p1s_plug", State: "on", LastUpdated: updated},
		{EntityID: "switch.b02_plug", State: "off", LastUpdated: updated},
	}
}

func dialPlugSession(t *testing.T, states []haEntity, release <-chan struct{}, entered chan struct{}) *plugSession {
	t.Helper()
	out := make(chan string, 8)
	srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
		mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, statesResult(t, states))
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-out:
				mustWrite(t, ctx, conn, msg)
			}
		}
	})

	var changes atomic.Int32
	s := New(srv.URL, haAccess)
	s.SetOnChange(func() {
		if release != nil {
			if !s.mu.TryLock() {
				t.Errorf("OnChange ran while the cache lock was held")
			} else {
				s.mu.Unlock()
			}
			_ = s.State("switch.a01_p1s_plug")
		}
		changes.Add(1)
		if entered != nil {
			entered <- struct{}{}
		}
		if release != nil {
			<-release
		}
	})
	s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, url, nil)
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("Run returned %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("Run did not return after cancel")
		}
	})

	waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 1 && s.Status() == "up" })
	if got := s.State("switch.a01_p1s_plug"); got != "on" {
		t.Fatalf("State(switch.a01_p1s_plug) = %q, want on", got)
	}
	return &plugSession{
		s:       s,
		changes: &changes,
		send: func(t *testing.T, msg string) {
			t.Helper()
			select {
			case out <- msg:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out sending event")
			}
		},
	}
}

func (p *plugSession) waitCalls(t *testing.T, want int32) {
	t.Helper()
	waitFor(t, 2*time.Second, func() bool { return p.changes.Load() >= want })
	time.Sleep(100 * time.Millisecond)
	if got := p.changes.Load(); got != want {
		t.Fatalf("OnChange calls = %d, want %d", got, want)
	}
}

func (p *plugSession) waitApplied(t *testing.T, entityID, state string, calls int32) {
	t.Helper()
	waitFor(t, 2*time.Second, func() bool {
		return p.s.State(entityID) == state && p.changes.Load() >= calls
	})
	time.Sleep(100 * time.Millisecond)
	if got := p.s.State(entityID); got != state {
		t.Fatalf("State(%s) = %q, want %s", entityID, got, state)
	}
	if got := p.changes.Load(); got != calls {
		t.Fatalf("OnChange calls = %d, want %d", got, calls)
	}
}

type setSession struct {
	s       *Session
	changes *atomic.Int32
	readers *atomic.Int32
	msgs    <-chan []byte
	send    func(t *testing.T, msg string)
}

func (p *setSession) state(entityID string) string {
	p.readers.Add(1)
	defer p.readers.Add(-1)
	return p.s.State(entityID)
}

func (p *setSession) updated(entityID string) (time.Time, bool) {
	p.readers.Add(1)
	defer p.readers.Add(-1)
	return cachedAt(p.s, entityID)
}

func startSetSession(t *testing.T, states []haEntity, holdReply, reject bool) *setSession {
	t.Helper()
	clientMsgs := make(chan []byte, 16)
	toClient := make(chan string, 8)
	srv := startHAServer(t, func(conn *websocket.Conn, ctx context.Context) {
		mustWrite(t, ctx, conn, `{"type":"auth_required","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, `{"type":"auth_ok","ha_version":"2026.12.0"}`)
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, statesResult(t, states))
		mustRead(t, ctx, conn)
		mustWrite(t, ctx, conn, `{"id":2,"type":"result","success":true}`)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case msg := <-toClient:
					mustWrite(t, ctx, conn, msg)
				}
			}
		}()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			copied := append([]byte(nil), data...)
			select {
			case clientMsgs <- copied:
			case <-ctx.Done():
				return
			}
			if holdReply {
				continue
			}
			var env struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &env) != nil || env.Type != "call_service" {
				continue
			}
			body := fmt.Sprintf(`{"id":%d,"type":"result","success":true}`, env.ID)
			if reject {
				body = fmt.Sprintf(`{"id":%d,"type":"result","success":false,"error":{"code":"not_found","message":"nope"}}`, env.ID)
			}
			select {
			case toClient <- body:
			case <-ctx.Done():
				return
			}
		}
	})

	var changes atomic.Int32
	var readers atomic.Int32
	s := New(srv.URL, haAccess)
	s.SetReconnectDelays([]time.Duration{time.Hour})
	s.SetOnChange(func() {
		if !s.mu.TryLock() {
			if readers.Load() == 0 {
				t.Errorf("OnChange ran while the cache lock was held")
			}
		} else {
			s.mu.Unlock()
		}
		changes.Add(1)
	})
	s.SetDial(func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, url, nil)
	})
	startSession(t, s)
	waitFor(t, 2*time.Second, func() bool { return changes.Load() >= 1 && s.Status() == "up" })
	return &setSession{
		s:       s,
		changes: &changes,
		readers: &readers,
		msgs:    clientMsgs,
		send: func(t *testing.T, msg string) {
			t.Helper()
			select {
			case toClient <- msg:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out sending to the socket")
			}
		},
	}
}

func wantService(id int, service, entityID string) string {
	return fmt.Sprintf(`{"id":%d,"type":"call_service","domain":"switch","service":%q,"target":{"entity_id":%q}}`, id, service, entityID)
}

func assertQuiet(t *testing.T, msgs <-chan []byte) {
	t.Helper()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case msg := <-msgs:
			t.Fatalf("sent %s", msg)
		case <-timer.C:
			return
		}
	}
}

func assertNoService(t *testing.T, msgs <-chan []byte) {
	t.Helper()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case msg := <-msgs:
			if bytes.Contains(msg, []byte(`"call_service"`)) {
				t.Fatalf("sent %s", msg)
			}
		case <-timer.C:
			return
		}
	}
}

func cachedAt(s *Session, entityID string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.cache[entityID]
	if !ok {
		return time.Time{}, false
	}
	return item.lastUpdated, true
}

func stateChangedEvent(entityID, newState string) string {
	return `{"id":3,"type":"event","event":{"event_type":"state_changed","data":{"entity_id":"` + entityID + `","new_state":` + newState + `}}}`
}

func newStateJSON(state, lastUpdated string) string {
	if lastUpdated == "" {
		return `{"state":"` + state + `"}`
	}
	return `{"state":"` + state + `","last_updated":"` + lastUpdated + `"}`
}

func mustHATime(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

type pipeHijacker struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (h *pipeHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, bufio.NewReadWriter(bufio.NewReader(h.conn), bufio.NewWriter(h.conn)), nil
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// dialPipe returns a client websocket over net.Pipe.
// The pipe has no socket buffer, so a peer that stops reading blocks Write of the ping frame.
func dialPipe(ctx context.Context, url string, serve func(*websocket.Conn)) (*websocket.Conn, *http.Response, error) {
	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		clientConn, serverConn := net.Pipe()
		hj := &pipeHijacker{ResponseRecorder: httptest.NewRecorder(), conn: serverConn}
		srv, err := websocket.Accept(hj, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, err
		}
		go func() {
			defer srv.CloseNow()
			serve(srv)
		}()
		resp := hj.Result()
		resp.Body = clientConn
		return resp, nil
	})
	return websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport},
	})
}

func holdAfterHandshake(conn *websocket.Conn, states string, stop <-chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	write := func(msg string) bool {
		return conn.Write(ctx, websocket.MessageText, []byte(msg)) == nil
	}
	read := func() bool {
		_, _, err := conn.Read(ctx)
		return err == nil
	}
	if !write(`{"type":"auth_required","ha_version":"2026.12.0"}`) ||
		!read() ||
		!write(`{"type":"auth_ok","ha_version":"2026.12.0"}`) ||
		!read() ||
		!write(states) ||
		!read() ||
		!write(`{"id":2,"type":"result","success":true}`) {
		return
	}
	<-stop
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
