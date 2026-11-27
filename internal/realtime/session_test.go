package realtime_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/bandesz/printago-buddy/internal/realtime"
)

func TestSessionConfig(t *testing.T) {
	const (
		storeID = "store-42"
		apiKey  = "abcdefghijklmnopqrstuvwxyz0123"
	)

	first := realtime.NewSessionConfig(storeID, apiKey)
	second := realtime.NewSessionConfig(storeID, apiKey)

	t.Run("credentials", func(t *testing.T) {
		if first.Username != storeID {
			t.Errorf("Username = %q, want %q", first.Username, storeID)
		}
		if first.Password != apiKey {
			t.Errorf("Password = %q, want API key %q", first.Password, apiKey)
		}
		if len(first.Password) >= len("ApiKey ") && first.Password[:len("ApiKey ")] == "ApiKey " {
			t.Errorf("Password = %q, want API key with no ApiKey prefix", first.Password)
		}
	})

	t.Run("clientID", func(t *testing.T) {
		want := regexp.MustCompile(`^apiclient_abcdefghijklmnopqrstuvwx_[0-9a-f]{8}$`)
		if !want.MatchString(first.ClientID) {
			t.Errorf("ClientID = %q, want apiclient_abcdefghijklmnopqrstuvwx_ plus 8 hex characters", first.ClientID)
		}
	})

	t.Run("suffixStable", func(t *testing.T) {
		want := regexp.MustCompile(`^apiclient_abcdefghijklmnopqrstuvwx_[0-9a-f]{8}$`)
		if !want.MatchString(first.ClientID) || first.ClientID != second.ClientID {
			t.Errorf("ClientID = %q on reconnect, want %q (same process suffix)", second.ClientID, first.ClientID)
		}
	})

	t.Run("shortKey", func(t *testing.T) {
		const shortKey = "short-key"
		short := realtime.NewSessionConfig(storeID, shortKey)
		want := regexp.MustCompile(`^apiclient_short-key_[0-9a-f]{8}$`)
		if !want.MatchString(short.ClientID) {
			t.Errorf("ClientID = %q, want the whole key as the middle part", short.ClientID)
		}
		if suffix(short.ClientID) != suffix(first.ClientID) {
			t.Errorf("suffix = %q, want process suffix %q", suffix(short.ClientID), suffix(first.ClientID))
		}
	})

	t.Run("dialURL", func(t *testing.T) {
		const want = "mqtts://realtime.printago.io:8883"
		if first.DialURL != want {
			t.Errorf("DialURL = %q, want %q", first.DialURL, want)
		}
	})

	t.Run("subscriptions", func(t *testing.T) {
		if !first.CleanSession {
			t.Error("CleanSession = false, want true")
		}
		want := []string{
			"stores/store-42/printer-stats/#",
			"stores/store-42/entities/print_jobs",
			"stores/store-42/entities/printers",
			"stores/store-42/entities/printer_slots",
			"stores/store-42/entities/materials",
			"stores/store-42/entities/material_variants",
			"stores/store-42/entities/part_material_assignments",
		}
		if len(first.Subscriptions) != len(want) {
			t.Fatalf("len(Subscriptions) = %d, want %d", len(first.Subscriptions), len(want))
		}
		for i, sub := range first.Subscriptions {
			if sub.Topic != want[i] || sub.QoS != 0 {
				t.Errorf("Subscriptions[%d] = {%q, QoS %d}, want {%q, QoS 0}", i, sub.Topic, sub.QoS, want[i])
			}
		}
	})
}

func suffix(clientID string) string {
	if len(clientID) < 8 {
		return clientID
	}
	return clientID[len(clientID)-8:]
}

func testSession() *realtime.Session {
	return realtime.NewSession(realtime.NewSessionConfig("store-42", "key"))
}

func TestClassifyMessage(t *testing.T) {
	const printerStatsTopic = "stores/store-42/printer-stats/p1"
	printing := []byte(`{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}`)

	t.Run("drop", func(t *testing.T) {
		s := testSession()
		if got := s.ClassifyMessage(printerStatsTopic, printing); got == realtime.MessageDrop {
			t.Fatal("valid printer-stats payload was dropped")
		}
		cases := [][]byte{
			nil,
			{},
			[]byte("{"),
			[]byte(`{}`),
			[]byte(`{"state":"printing"}`),
			[]byte(`{"printerId":""}`),
		}
		for _, payload := range cases {
			if got := s.ClassifyMessage(printerStatsTopic, payload); got != realtime.MessageDrop {
				t.Errorf("payload %q class = %v, want drop", payload, got)
			}
		}
		stats := s.PrinterStats()
		if len(stats) != 1 || stats["p1"].State != "printing" {
			t.Errorf("stats after drop = %+v, want the previous p1 stat", stats)
		}
	})

	t.Run("entityTopics", func(t *testing.T) {
		s := testSession()
		s.ClassifyMessage(printerStatsTopic, printing)
		topics := []string{
			"stores/store-42/entities/print_jobs",
			"stores/store-42/entities/printers",
			"stores/store-42/entities/printer_slots",
			"stores/store-42/entities/materials",
			"stores/store-42/entities/material_variants",
			"stores/store-42/entities/part_material_assignments",
		}
		body := []byte(`{"printerId":"p9","state":"idle","isOnline":false,"receivedAt":"x","expiresAt":"y"}`)
		for _, topic := range topics {
			if got := s.ClassifyMessage(topic, body); got != realtime.MessageRefetch {
				t.Errorf("%s class = %v, want refetch", topic, got)
			}
		}
		stats := s.PrinterStats()
		if len(stats) != 1 || stats["p1"].State != "printing" {
			t.Errorf("stats = %+v, want stored stats unchanged", stats)
		}
		if _, ok := stats["p9"]; ok {
			t.Error("entity payload stored a printer stat")
		}
	})

	t.Run("parts", func(t *testing.T) {
		s := testSession()
		s.ClassifyMessage(printerStatsTopic, printing)
		got := s.ClassifyMessage("stores/store-42/entities/parts", []byte(`{"printerId":"p9","state":"idle","isOnline":true,"receivedAt":"a","expiresAt":"b"}`))
		if got == realtime.MessageRefetch {
			t.Fatal("parts topic requested a refetch")
		}
		stats := s.PrinterStats()
		if _, ok := stats["p9"]; ok || len(stats) != 1 || stats["p1"].PrinterID != "p1" {
			t.Errorf("stats = %+v, want p1 only", stats)
		}
	})
}

func TestPrinterStats(t *testing.T) {
	s := testSession()
	payload := []byte(`{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}`)
	if got := s.ClassifyMessage("stores/store-42/printer-stats/p1", payload); got == realtime.MessageRefetch || got == realtime.MessageDrop {
		t.Fatalf("ClassifyMessage() = %v, want a stored printer stat", got)
	}

	stat, ok := s.PrinterStats()["p1"]
	if !ok {
		t.Fatal("PrinterStats() missing p1")
	}
	if stat.PrinterID != "p1" || stat.State != "printing" || !stat.IsOnline || stat.ReceivedAt != "t1" || stat.ExpiresAt != "t2" {
		t.Errorf("stat = %+v, want the printer-stats payload", stat)
	}
	if string(stat.Raw) != string(payload) {
		t.Errorf("Raw = %s, want the original JSON object", stat.Raw)
	}
	payload[0] = 'X'
	if s.PrinterStats()["p1"].Raw[0] == 'X' {
		t.Error("stored Raw aliases the payload buffer")
	}

	second := []byte(`{"printerId":"p1","state":"idle","isOnline":false,"receivedAt":"t3","expiresAt":"t4"}`)
	s.ClassifyMessage("stores/store-42/printer-stats/p1", second)
	other := []byte(`{"printerId":"p2","state":"printing","isOnline":true,"receivedAt":"t5","expiresAt":"t6"}`)
	s.ClassifyMessage("stores/store-42/printer-stats/p2", other)

	stats := s.PrinterStats()
	if len(stats) != 2 {
		t.Fatalf("len(PrinterStats()) = %d, want 2", len(stats))
	}
	if stats["p1"].State != "idle" || stats["p1"].IsOnline || stats["p1"].ReceivedAt != "t3" || stats["p1"].ExpiresAt != "t4" || string(stats["p1"].Raw) != string(second) {
		t.Errorf("p1 = %+v, want the second payload", stats["p1"])
	}
	if stats["p2"].PrinterID != "p2" || stats["p2"].State != "printing" || !stats["p2"].IsOnline {
		t.Errorf("p2 = %+v, want the p2 payload kept beside p1", stats["p2"])
	}

	stats["p1"] = realtime.PrinterStat{PrinterID: "changed"}
	if s.PrinterStats()["p1"].PrinterID != "p1" {
		t.Error("PrinterStats() returned the stored map")
	}
	raw := s.PrinterStats()["p1"].Raw
	raw[0] = 'X'
	if s.PrinterStats()["p1"].Raw[0] == 'X' {
		t.Error("PrinterStats() Raw aliases the stored object")
	}
}

func TestCoalescedRefetch(t *testing.T) {
	logs := captureLogs(t)
	const storeID = "store-42"
	const printerStatsTopic = "stores/store-42/printer-stats/p1"
	const partsTopic = "stores/store-42/entities/parts"
	printing := []byte(`{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}`)
	wantTopics := subscriptionTopics(storeID)

	t.Run("entitySignals", func(t *testing.T) {
		const window = 100 * time.Millisecond
		rec := &callRecorder{}
		s := testSession()
		s.SetCoalesceWindow(window)
		s.SetInvalidator(invalidateFunc(rec.invalidate))
		s.SetRefetch(rec.refetch)

		broker := newFakeBroker(t, nil)
		broker.pubs = []mqttPub{
			{topic: "stores/store-42/entities/print_jobs", payload: []byte(`{}`)},
			{topic: "stores/store-42/entities/printers", payload: []byte(`{}`)},
		}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before the coalesced refetch", err)
		case <-broker.published:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for entity messages to be written")
		}

		delivered := time.Now()
		deadline := delivered.Add(window - 20*time.Millisecond)
		for time.Now().Before(deadline) {
			if rec.refetchCount() != 0 {
				t.Fatalf("refetch ran %s after delivery, before the %s window", time.Since(delivered), window)
			}
			time.Sleep(5 * time.Millisecond)
		}
		waitRefetch(t, rec, 1)
		if elapsed := time.Since(delivered); elapsed < window-20*time.Millisecond {
			t.Fatalf("refetch ran after %s, want the %s window to elapse", elapsed, window)
		}
		time.Sleep(window)
		if got := rec.snapshot(); len(got) != 2 || got[0] != "invalidate" || got[1] != "refetch" {
			t.Fatalf("calls = %v, want one invalidate before one refetch", got)
		}
	})

	t.Run("printerStats", func(t *testing.T) {
		const window = 30 * time.Millisecond
		rec := &callRecorder{}
		s := testSession()
		s.SetCoalesceWindow(window)
		s.SetInvalidator(invalidateFunc(rec.invalidate))
		s.SetRefetch(rec.refetch)

		broker := newFakeBroker(t, nil)
		broker.pubs = []mqttPub{{topic: printerStatsTopic, payload: printing}}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before the printer-stats message", err)
		case <-broker.published:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the printer-stats message")
		}
		waitStat(t, s, "p1", "printing")
		time.Sleep(window + 40*time.Millisecond)
		if got := rec.snapshot(); len(got) != 0 {
			t.Fatalf("calls = %v, want no refetch for printer-stats", got)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		wantErr := errors.New("stop realtime session")
		ctx, cancel := contextWithErr(wantErr)
		s := testSession()
		broker := newFakeBroker(t, nil)
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before cancel", err)
		case <-broker.subscribed:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the session to connect")
		}
		cancel()
		select {
		case err := <-errCh:
			if err != wantErr {
				t.Fatalf("Run() = %v, want %v", err, wantErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
	})

	t.Run("dialError", func(t *testing.T) {
		const interval = 20 * time.Millisecond
		wantErr := errors.New("stop dial retries")
		cfg := realtime.NewSessionConfig(storeID, "key")
		cfg.CleanSession = false
		s := realtime.NewSession(cfg)
		s.SetConnectRetryInterval(interval)

		var dials atomic.Int32
		var mu sync.Mutex
		var recordedAuto, recordedRetry, recordedClean bool
		var recordedInterval time.Duration
		var recordedServer string
		dialer := func(uri *url.URL, opts mqtt.ClientOptions) (net.Conn, error) {
			mu.Lock()
			if dials.Load() == 0 {
				recordedAuto = opts.AutoReconnect
				recordedRetry = opts.ConnectRetry
				recordedClean = opts.CleanSession
				recordedInterval = opts.ConnectRetryInterval
				if uri != nil {
					recordedServer = uri.String()
				}
			}
			mu.Unlock()
			dials.Add(1)
			return nil, errors.New("dial failed")
		}

		ctx, cancel := contextWithErr(wantErr)
		errCh := goRun(t, ctx, cancel, s, dialer)

		deadline := time.Now().Add(2 * time.Second)
		for dials.Load() < 2 && time.Now().Before(deadline) {
			select {
			case err := <-errCh:
				t.Fatalf("Run returned %v after %d dials, before cancel", err, dials.Load())
			default:
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got := dials.Load(); got < 2 {
			t.Fatalf("dials = %d, want a retry before cancel", got)
		}
		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v on dial error before cancel", err)
		default:
		}

		mu.Lock()
		gotAuto, gotRetry, gotClean := recordedAuto, recordedRetry, recordedClean
		gotInterval, gotServer := recordedInterval, recordedServer
		mu.Unlock()
		if !gotAuto || !gotRetry {
			t.Fatalf("AutoReconnect=%v ConnectRetry=%v, want both on", gotAuto, gotRetry)
		}
		if gotInterval != interval {
			t.Fatalf("ConnectRetryInterval = %s, want injected %s", gotInterval, interval)
		}
		if gotClean {
			t.Fatal("CleanSession = true, want the SessionConfig value false")
		}
		if gotServer != "mqtts://realtime.printago.io:8883" {
			t.Fatalf("broker = %q, want mqtts://realtime.printago.io:8883", gotServer)
		}

		cancel()
		select {
		case err := <-errCh:
			if err != wantErr {
				t.Fatalf("Run() = %v, want %v", err, wantErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after cancel")
		}
	})

	t.Run("reconnect", func(t *testing.T) {
		s := testSession()
		broker := newFakeBroker(t, &fakeBrokerConfig{reconnect: true})
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		first := waitSubs(t, errCh, broker.subscribed)
		second := waitSubs(t, errCh, broker.subscribed)
		assertTopics(t, first, wantTopics)
		assertTopics(t, second, wantTopics)

		auto, retry, clean, interval, server := broker.options()
		if !auto || !retry {
			t.Fatalf("AutoReconnect=%v ConnectRetry=%v, want both on", auto, retry)
		}
		if interval != 5*time.Second {
			t.Fatalf("ConnectRetryInterval = %s, want the production default 5s", interval)
		}
		if !clean {
			t.Fatal("CleanSession = false, want the SessionConfig value true")
		}
		if server != "mqtts://realtime.printago.io:8883" {
			t.Fatalf("broker = %q, want mqtts://realtime.printago.io:8883", server)
		}
	})

	t.Run("dropped", func(t *testing.T) {
		logs.reset()
		rec := &callRecorder{}
		s := testSession()
		s.SetCoalesceWindow(30 * time.Millisecond)
		s.SetInvalidator(invalidateFunc(rec.invalidate))
		s.SetRefetch(rec.refetch)

		broker := newFakeBroker(t, nil)
		broker.pubs = []mqttPub{
			{topic: printerStatsTopic, payload: printing},
			{topic: printerStatsTopic, payload: nil},
			{topic: printerStatsTopic, payload: []byte("{")},
			{topic: printerStatsTopic, payload: []byte(`{"state":"printing"}`)},
			{topic: partsTopic, payload: []byte(`{"printerId":"p9","state":"idle","isOnline":true,"receivedAt":"a","expiresAt":"b"}`)},
		}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before dropped payloads were handled", err)
		case <-broker.published:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for payloads")
		}
		waitStat(t, s, "p1", "printing")
		waitDrops(t, logs, 3)
		time.Sleep(40 * time.Millisecond)

		if got := logs.dropTopics(); len(got) != 3 {
			t.Fatalf("drop logs = %d (%v), want 3 printer-stats drops and no parts log", len(got), got)
		}
		for _, topic := range logs.dropTopics() {
			if topic == partsTopic {
				t.Fatal("ignored parts topic was logged as a drop")
			}
			if topic != printerStatsTopic {
				t.Fatalf("drop topic = %q, want %q", topic, printerStatsTopic)
			}
		}
		stats := s.PrinterStats()
		if len(stats) != 1 || stats["p1"].State != "printing" || stats["p1"].PrinterID != "p1" {
			t.Fatalf("stats = %+v, want the previous p1 stat", stats)
		}
		if _, ok := stats["p9"]; ok {
			t.Fatal("ignored topic stored a printer stat")
		}
		if got := rec.snapshot(); len(got) != 0 {
			t.Fatalf("calls = %v, want no refetch for drops or an ignored topic", got)
		}
	})
}

type invalidateFunc func()

func (f invalidateFunc) Invalidate() { f() }

type callRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *callRecorder) invalidate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "invalidate")
}

func (r *callRecorder) refetch(context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "refetch")
}

func (r *callRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	copy(out, r.events)
	return out
}

func (r *callRecorder) refetchCount() int {
	n := 0
	for _, event := range r.snapshot() {
		if event == "refetch" {
			n++
		}
	}
	return n
}

type ctxWithErr struct {
	context.Context
	err error
}

func (c ctxWithErr) Err() error {
	if c.Context.Err() != nil {
		return c.err
	}
	return nil
}

func contextWithErr(err error) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	return ctxWithErr{Context: ctx, err: err}, cancel
}

func goRun(t *testing.T, ctx context.Context, cancel context.CancelFunc, s *realtime.Session, dialer mqtt.OpenConnectionFunc) <-chan error {
	t.Helper()
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				errCh <- fmt.Errorf("panic: %v", recovered)
			}
		}()
		errCh <- s.Run(ctx, dialer)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Errorf("Run did not return after cancel")
		}
	})
	return errCh
}

func subscriptionTopics(storeID string) []string {
	cfg := realtime.NewSessionConfig(storeID, "key")
	topics := make([]string, len(cfg.Subscriptions))
	for i, sub := range cfg.Subscriptions {
		topics[i] = sub.Topic
	}
	return topics
}

func waitRefetch(t *testing.T, rec *callRecorder, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec.refetchCount() >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("refetch count = %d, want %d; calls = %v", rec.refetchCount(), n, rec.snapshot())
}

func waitStat(t *testing.T, s *realtime.Session, id, state string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if stat, ok := s.PrinterStats()[id]; ok && stat.State == state {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("PrinterStats()[%s] = %+v, want state %s", id, s.PrinterStats()[id], state)
}

type logCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	prev := slog.Default()
	cap := &logCapture{}
	slog.SetDefault(slog.New(cap))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return cap
}

func (l *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (l *logCapture) Handle(_ context.Context, record slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record.Clone())
	return nil
}

func (l *logCapture) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logCapture) WithGroup(string) slog.Handler { return l }

func (l *logCapture) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = nil
}

func (l *logCapture) dropTopics() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var topics []string
	for _, record := range l.records {
		if !strings.Contains(record.Message, "dropped") {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "topic" {
				if topic, ok := attr.Value.Any().(string); ok {
					topics = append(topics, topic)
				}
			}
			return true
		})
	}
	return topics
}

func waitDrops(t *testing.T, logs *logCapture, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(logs.dropTopics()) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("drop logs = %v, want %d", logs.dropTopics(), n)
}

type mqttPub struct {
	topic   string
	payload []byte
}

type fakeBrokerConfig struct {
	reconnect bool
}

type subscribedRound struct {
	topics []string
	badQoS bool
}

type fakeBroker struct {
	reconnect bool
	pubs      []mqttPub

	mu         sync.Mutex
	auto       bool
	retry      bool
	clean      bool
	interval   time.Duration
	server     string
	sawOptions bool
	subCount   int

	subscribed chan subscribedRound
	published  chan struct{}
	pubOnce    sync.Once
}

func newFakeBroker(t *testing.T, cfg *fakeBrokerConfig) *fakeBroker {
	t.Helper()
	b := &fakeBroker{
		subscribed: make(chan subscribedRound, 4),
		published:  make(chan struct{}),
	}
	if cfg != nil {
		b.reconnect = cfg.reconnect
	}
	return b
}

func (b *fakeBroker) dial(uri *url.URL, opts mqtt.ClientOptions) (net.Conn, error) {
	b.mu.Lock()
	if !b.sawOptions {
		b.sawOptions = true
		b.auto = opts.AutoReconnect
		b.retry = opts.ConnectRetry
		b.clean = opts.CleanSession
		b.interval = opts.ConnectRetryInterval
		if uri != nil {
			b.server = uri.String()
		}
	}
	b.mu.Unlock()
	client, server := net.Pipe()
	go b.serve(server)
	return client, nil
}

func (b *fakeBroker) options() (auto, retry, clean bool, interval time.Duration, server string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.auto, b.retry, b.clean, b.interval, b.server
}

func (b *fakeBroker) serve(conn net.Conn) {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return
	}
	if _, err := packets.ReadPacket(conn); err != nil {
		return
	}
	ack := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
	if err := ack.Write(conn); err != nil {
		return
	}

	var topics []string
	var qoss []byte
	for len(topics) < 7 {
		pkt, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		sub, ok := pkt.(*packets.SubscribePacket)
		if !ok {
			continue
		}
		reply := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
		reply.MessageID = sub.MessageID
		reply.ReturnCodes = make([]byte, len(sub.Topics))
		if err := reply.Write(conn); err != nil {
			return
		}
		topics = append(topics, sub.Topics...)
		qoss = append(qoss, sub.Qoss...)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return
	}
	badQoS := false
	for _, qos := range qoss {
		if qos != 0 {
			badQoS = true
		}
	}
	b.subscribed <- subscribedRound{topics: topics, badQoS: badQoS}

	b.mu.Lock()
	b.subCount++
	closeFirst := b.reconnect && b.subCount == 1
	var pubs []mqttPub
	if !closeFirst {
		select {
		case <-b.published:
		default:
			pubs = append(pubs, b.pubs...)
		}
	}
	b.mu.Unlock()

	if !closeFirst {
		for _, pub := range pubs {
			pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
			pkt.TopicName = pub.topic
			pkt.Payload = pub.payload
			if err := pkt.Write(conn); err != nil {
				return
			}
		}
		if len(pubs) > 0 {
			b.pubOnce.Do(func() { close(b.published) })
		}
	}

	if closeFirst {
		return
	}
	for {
		pkt, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		if _, ok := pkt.(*packets.PingreqPacket); ok {
			pong := packets.NewControlPacket(packets.Pingresp)
			if err := pong.Write(conn); err != nil {
				return
			}
		}
	}
}

func waitSubs(t *testing.T, errCh <-chan error, ch <-chan subscribedRound) subscribedRound {
	t.Helper()
	select {
	case err := <-errCh:
		t.Fatalf("Run returned %v before subscribe", err)
	case round := <-ch:
		return round
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subscribe")
	}
	return subscribedRound{}
}

func assertTopics(t *testing.T, got subscribedRound, want []string) {
	t.Helper()
	if got.badQoS || !sameTopics(got.topics, want) {
		t.Fatalf("subscribe = %v, want %v at QoS 0", got.topics, want)
	}
}

func sameTopics(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := make(map[string]int, len(got))
	for _, topic := range got {
		seen[topic]++
	}
	for _, topic := range want {
		seen[topic]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}
