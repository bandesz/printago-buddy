// Package realtime holds the Printago MQTT session.
package realtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	dialURL                     = "mqtts://realtime.printago.io:8883"
	clientIDKeyLen              = 24
	defaultCoalesceWindow       = 200 * time.Millisecond
	defaultConnectRetryInterval = 5 * time.Second
)

// processSuffix is generated once per process and reused on reconnect.
var processSuffix = newProcessSuffix()

func newProcessSuffix() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf[:])
}

// Subscription is one broker topic at a QoS.
type Subscription struct {
	Topic string
	QoS   byte
}

// SessionConfig is the broker dial settings for one store.
type SessionConfig struct {
	Username      string
	Password      string
	ClientID      string
	DialURL       string
	CleanSession  bool
	Subscriptions []Subscription
}

// NewSessionConfig builds session settings for a store and API key.
func NewSessionConfig(storeID, apiKey string) SessionConfig {
	return SessionConfig{
		Username:      storeID,
		Password:      apiKey,
		ClientID:      clientID(apiKey),
		DialURL:       dialURL,
		CleanSession:  true,
		Subscriptions: subscriptions(storeID),
	}
}

func clientID(apiKey string) string {
	middle := apiKey
	if len(middle) > clientIDKeyLen {
		middle = middle[:clientIDKeyLen]
	}
	return "apiclient_" + middle + "_" + processSuffix
}

func subscriptions(storeID string) []Subscription {
	paths := []string{
		"printer-stats/#",
		"entities/print_jobs",
		"entities/printers",
		"entities/printer_slots",
		"entities/materials",
		"entities/material_variants",
		"entities/part_material_assignments",
	}
	out := make([]Subscription, len(paths))
	for i, path := range paths {
		out[i] = Subscription{
			Topic: "stores/" + storeID + "/" + path,
			QoS:   0,
		}
	}
	return out
}

// MessageClass is how one broker message is handled.
type MessageClass int

const (
	// MessageNone is a stored printer stat or an ignored topic. It does not refetch.
	MessageNone MessageClass = iota
	// MessageDrop is an empty payload, invalid JSON, or a printer-stats object without printerId.
	MessageDrop
	// MessageRefetch is one of the six entity topics.
	MessageRefetch
)

// PrinterStat is the latest printer-stats object for one printer.
type PrinterStat struct {
	PrinterID  string
	State      string
	IsOnline   bool
	ReceivedAt string
	ExpiresAt  string
	Raw        json.RawMessage
}

// Session stores printer stats from broker messages.
type Session struct {
	cfg SessionConfig

	mu             sync.Mutex
	stats          map[string]PrinterStat
	invalidator    Invalidator
	refetch        func(context.Context)
	coalesceWindow time.Duration
	connectRetry   time.Duration
	runCtx         context.Context
	timer          *time.Timer
}

// NewSession starts a session using the store subscriptions in cfg.
func NewSession(cfg SessionConfig) *Session {
	return &Session{cfg: cfg}
}

// ClassifyMessage stores a printer stat or reports a refetch or a drop.
func (s *Session) ClassifyMessage(topic string, payload []byte) MessageClass {
	if s.entityTopic(topic) {
		return MessageRefetch
	}
	if !s.printerStatsTopic(topic) {
		return MessageNone
	}
	stat, ok := parsePrinterStat(payload)
	if !ok {
		return MessageDrop
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stats == nil {
		s.stats = make(map[string]PrinterStat)
	}
	s.stats[stat.PrinterID] = stat
	return MessageNone
}

// PrinterStats returns a copy of the stored printer stats.
func (s *Session) PrinterStats() map[string]PrinterStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]PrinterStat, len(s.stats))
	for id, stat := range s.stats {
		stat.Raw = bytes.Clone(stat.Raw)
		out[id] = stat
	}
	return out
}

func (s *Session) entityTopic(topic string) bool {
	for _, sub := range s.cfg.Subscriptions {
		if strings.HasSuffix(sub.Topic, "/#") {
			continue
		}
		if sub.Topic == topic {
			return true
		}
	}
	return false
}

func (s *Session) printerStatsTopic(topic string) bool {
	for _, sub := range s.cfg.Subscriptions {
		prefix, ok := strings.CutSuffix(sub.Topic, "/#")
		if !ok || !strings.HasSuffix(prefix, "/printer-stats") {
			continue
		}
		if topic == prefix || strings.HasPrefix(topic, prefix+"/") {
			return true
		}
	}
	return false
}

// Invalidator drops cached REST reads before a refetch.
type Invalidator interface {
	Invalidate()
}

// SetInvalidator installs the cache invalidator Run calls before refetch.
func (s *Session) SetInvalidator(invalidator Invalidator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidator = invalidator
}

// SetRefetch installs the function Run calls after Invalidate.
func (s *Session) SetRefetch(refetch func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refetch = refetch
}

// SetCoalesceWindow overrides the production coalesce window for tests.
func (s *Session) SetCoalesceWindow(window time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.coalesceWindow = window
}

// SetConnectRetryInterval overrides the production connect-retry interval for tests.
func (s *Session) SetConnectRetryInterval(interval time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connectRetry = interval
}

// Run connects to the broker and refetches after coalesced entity messages.
// It returns ctx.Err() when ctx is canceled. A dial error is retried until then.
func (s *Session) Run(ctx context.Context, dialer mqtt.OpenConnectionFunc) error {
	s.mu.Lock()
	s.runCtx = ctx
	s.mu.Unlock()
	defer s.stopRefetch()

	client := mqtt.NewClient(s.clientOptions(dialer))
	token := client.Connect()
	defer client.Disconnect(0)

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-token.Done():
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := token.Error(); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *Session) clientOptions(dialer mqtt.OpenConnectionFunc) *mqtt.ClientOptions {
	opts := mqtt.NewClientOptions()
	opts.AddBroker(s.cfg.DialURL)
	opts.SetClientID(s.cfg.ClientID)
	opts.SetUsername(s.cfg.Username)
	opts.SetPassword(s.cfg.Password)
	opts.SetCleanSession(s.cfg.CleanSession)
	opts.SetAutoReconnect(true)
	opts.SetConnectRetry(true)
	opts.SetConnectRetryInterval(s.connectRetryInterval())
	opts.SetOrderMatters(false)
	opts.SetOnConnectHandler(func(client mqtt.Client) {
		s.subscribe(client)
	})
	opts.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		slog.Error("mqtt: broker connection lost", "error", err)
	})
	opts.SetConnectionNotificationHandler(func(_ mqtt.Client, notification mqtt.ConnectionNotification) {
		failed, ok := notification.(mqtt.ConnectionNotificationBrokerFailed)
		if !ok {
			return
		}
		broker := ""
		if failed.Broker != nil {
			broker = failed.Broker.String()
		}
		slog.Error("mqtt: dial failed", "broker", broker, "error", failed.Reason)
	})
	opts.SetDefaultPublishHandler(func(_ mqtt.Client, message mqtt.Message) {
		s.handleMessage(message.Topic(), message.Payload())
	})
	if dialer != nil {
		opts.SetCustomOpenConnectionFn(dialer)
	}
	return opts
}

func (s *Session) connectRetryInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connectRetry > 0 {
		return s.connectRetry
	}
	return defaultConnectRetryInterval
}

func (s *Session) subscribe(client mqtt.Client) {
	filters := make(map[string]byte, len(s.cfg.Subscriptions))
	for _, sub := range s.cfg.Subscriptions {
		filters[sub.Topic] = sub.QoS
	}
	token := client.SubscribeMultiple(filters, nil)
	token.Wait()
	if err := token.Error(); err != nil {
		slog.Error("mqtt: subscribe failed", "error", err)
	}
}

func (s *Session) handleMessage(topic string, payload []byte) {
	switch s.ClassifyMessage(topic, payload) {
	case MessageRefetch:
		s.scheduleRefetch()
	case MessageDrop:
		slog.Warn("mqtt: dropped message", "topic", topic)
	case MessageNone:
	}
}

func (s *Session) scheduleRefetch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		return
	}
	window := s.coalesceWindow
	if window <= 0 {
		window = defaultCoalesceWindow
	}
	s.timer = time.AfterFunc(window, s.fireRefetch)
}

func (s *Session) fireRefetch() {
	s.mu.Lock()
	s.timer = nil
	invalidator := s.invalidator
	refetch := s.refetch
	ctx := s.runCtx
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if invalidator != nil {
		invalidator.Invalidate()
	}
	if refetch != nil {
		refetch(ctx)
	}
}

func (s *Session) stopRefetch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runCtx = nil
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

func parsePrinterStat(payload []byte) (PrinterStat, bool) {
	if len(payload) == 0 {
		return PrinterStat{}, false
	}
	var body struct {
		PrinterID  string `json:"printerId"`
		State      string `json:"state"`
		IsOnline   bool   `json:"isOnline"`
		ReceivedAt string `json:"receivedAt"`
		ExpiresAt  string `json:"expiresAt"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.PrinterID == "" {
		return PrinterStat{}, false
	}
	return PrinterStat{
		PrinterID:  body.PrinterID,
		State:      body.State,
		IsOnline:   body.IsOnline,
		ReceivedAt: body.ReceivedAt,
		ExpiresAt:  body.ExpiresAt,
		Raw:        bytes.Clone(payload),
	}, true
}
