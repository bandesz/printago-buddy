// Package realtime holds the Printago MQTT session.
package realtime

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
)

const (
	dialURL        = "mqtts://realtime.printago.io:8883"
	clientIDKeyLen = 24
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
	subscriptions []Subscription

	mu    sync.Mutex
	stats map[string]PrinterStat
}

// NewSession starts a session using the store subscriptions in cfg.
func NewSession(cfg SessionConfig) *Session {
	return &Session{subscriptions: cfg.Subscriptions}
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
	for _, sub := range s.subscriptions {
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
	for _, sub := range s.subscriptions {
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
