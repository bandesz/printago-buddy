// Package realtime holds the Printago MQTT session.
package realtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	dialURL                     = "wss://realtime.printago.io"
	clientIDKeyLen              = 24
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
	// MessageNone is a stored printer stat or an ignored topic.
	MessageNone MessageClass = iota
	// MessageDrop is an empty payload, invalid JSON, or a printer-stats object without printerId.
	MessageDrop
	// MessageEntity is one of the six entity topics.
	MessageEntity
)

// Store receives broker connection state and entity payloads.
type Store interface {
	Connected(context.Context)
	ConnectionLost()
	Enqueue(topic string, payload []byte)
}

// Heater is one nozzle, bed, or chamber reading from a printer stat.
type Heater struct {
	Kind    string // nozzle, bed, or chamber
	Index   int
	Current *float64
	Target  *float64
}

// PrinterStat is the latest printer-stats object for one printer.
// PrintPercent, PrintMinutesLeft, and TaskName come from data.print.
// Time remaining is minutes. TaskName is the file on the printer, including
// a print that has no Printago job. A missing print section leaves the
// pointers nil and TaskName empty.
type PrinterStat struct {
	PrinterID        string
	State            string
	IsOnline         bool
	onlineKnown      bool
	ReceivedAt       string
	ExpiresAt        string
	deadline         time.Time
	PrintJobID       string
	TaskName         string
	PrintPercent     *float64
	PrintMinutesLeft *float64
	Heaters          []Heater
	ChamberLight     string // "on", "off", or ""
	// Sequence counts printer-stat messages stored for this printer.
	// ClassifyMessage starts at 1 and increments on each store. Parsing leaves it 0.
	Sequence uint64
	Raw      json.RawMessage
}

// Session stores printer stats from broker messages.
type Session struct {
	cfg SessionConfig

	mu                 sync.Mutex
	stats              map[string]PrinterStat
	sequences          map[string]uint64
	expiry             map[string]*time.Timer
	store              Store
	connectRetry       time.Duration
	progressNotify     func()
	progressScheduled  bool
	statNotifyInterval time.Duration
	statScheduled      bool
	lastStatNotify     time.Time
}

// SetPrintProgressNotify registers the callback for a print-progress change
// and for a heater or chamber-light change. Progress bursts call it once
// after 200ms. Heater and chamber-light changes call the same function at
// most once per stat interval. The default interval is 5s. The first
// stat-only change waits 200ms.
func (s *Session) SetPrintProgressNotify(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.progressNotify = fn
}

// SetStatNotifyInterval overrides how long a later heater or chamber-light
// change waits after the previous stat notify. The default is 5s.
func (s *Session) SetStatNotifyInterval(interval time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statNotifyInterval = interval
}

// NewSession starts a session using the store subscriptions in cfg.
func NewSession(cfg SessionConfig) *Session {
	return &Session{cfg: cfg}
}

// ClassifyMessage stores a printer stat or reports an entity message or a drop.
func (s *Session) ClassifyMessage(topic string, payload []byte) MessageClass {
	if s.entityTopic(topic) {
		return MessageEntity
	}
	if !s.printerStatsTopic(topic) {
		return MessageNone
	}
	stat, ok := parsePrinterStat(payload)
	if !ok {
		return MessageDrop
	}
	s.mu.Lock()
	if s.stats == nil {
		s.stats = make(map[string]PrinterStat)
		s.sequences = make(map[string]uint64)
		s.expiry = make(map[string]*time.Timer)
	}
	prev, had := s.stats[stat.PrinterID]
	id := stat.PrinterID
	s.sequences[id]++
	stat.Sequence = s.sequences[id]
	if timer := s.expiry[id]; timer != nil {
		timer.Stop()
		delete(s.expiry, id)
	}
	deadline, err := time.Parse(time.RFC3339Nano, stat.ExpiresAt)
	if err != nil {
		deadline = time.Now().Add(time.Minute)
	}
	stat.deadline = deadline
	sequence := stat.Sequence
	s.expiry[id] = time.AfterFunc(time.Until(deadline), func() {
		s.mu.Lock()
		if s.stats[id].Sequence != sequence {
			s.mu.Unlock()
			return
		}
		delete(s.stats, id)
		delete(s.expiry, id)
		s.mu.Unlock()
		s.schedulePrintProgressNotify()
	})
	s.stats[stat.PrinterID] = stat
	s.mu.Unlock()
	if printProgressChanged(had, prev, stat) {
		s.schedulePrintProgressNotify()
	} else if printerStatChanged(had, prev, stat) {
		s.scheduleStatNotify()
	}
	return MessageNone
}

// Offline distinguishes explicit offline reports from omitted connectivity.
func (stat PrinterStat) Offline() bool { return stat.onlineKnown && !stat.IsOnline }
func (stat PrinterStat) Expired() bool {
	if !stat.deadline.IsZero() {
		return !time.Now().Before(stat.deadline)
	}
	deadline, err := time.Parse(time.RFC3339Nano, stat.ExpiresAt)
	return err == nil && !time.Now().Before(deadline)
}

func (s *Session) clearStats() {
	s.mu.Lock()
	for _, timer := range s.expiry {
		timer.Stop()
	}
	clear(s.expiry)
	clear(s.stats)
	s.mu.Unlock()
}

func printProgressChanged(had bool, prev, next PrinterStat) bool {
	if prev.State != next.State || prev.Offline() != next.Offline() {
		return true
	}
	if !had {
		return next.PrintPercent != nil || next.PrintMinutesLeft != nil || next.PrintJobID != ""
	}
	return !sameFloat(prev.PrintPercent, next.PrintPercent) ||
		!sameFloat(prev.PrintMinutesLeft, next.PrintMinutesLeft) ||
		prev.PrintJobID != next.PrintJobID
}

func sameFloat(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func printerStatChanged(had bool, prev, next PrinterStat) bool {
	if !had {
		return len(next.Heaters) > 0 || next.ChamberLight != ""
	}
	return prev.ChamberLight != next.ChamberLight || !sameHeaters(prev.Heaters, next.Heaters)
}

func sameHeaters(a, b []Heater) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Index != b[i].Index ||
			!sameFloat(a[i].Current, b[i].Current) || !sameFloat(a[i].Target, b[i].Target) {
			return false
		}
	}
	return true
}

const (
	printProgressNotifyDelay  = 200 * time.Millisecond
	defaultStatNotifyInterval = 5 * time.Second
)

func (s *Session) schedulePrintProgressNotify() {
	s.mu.Lock()
	fn := s.progressNotify
	if fn == nil || s.progressScheduled {
		s.mu.Unlock()
		return
	}
	s.progressScheduled = true
	s.mu.Unlock()
	time.AfterFunc(printProgressNotifyDelay, func() {
		s.mu.Lock()
		s.progressScheduled = false
		fn := s.progressNotify
		s.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
}

func (s *Session) scheduleStatNotify() {
	s.mu.Lock()
	fn := s.progressNotify
	if fn == nil || s.statScheduled {
		s.mu.Unlock()
		return
	}
	delay := s.statNotifyDelayLocked()
	s.statScheduled = true
	s.mu.Unlock()
	time.AfterFunc(delay, func() {
		s.mu.Lock()
		s.statScheduled = false
		s.lastStatNotify = time.Now()
		fn := s.progressNotify
		s.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
}

// statNotifyDelayLocked reports how long to wait before the next stat callback.
// The first stat-only change waits 200ms. A progress callback already queued
// for this burst will read the latest stat, so that first stat notify waits
// the interval instead of firing again on the 200ms path. Later stat-only
// changes wait until the interval after the previous stat-only fire.
func (s *Session) statNotifyDelayLocked() time.Duration {
	interval := s.statNotifyInterval
	if interval <= 0 {
		interval = defaultStatNotifyInterval
	}
	if s.lastStatNotify.IsZero() {
		if s.progressScheduled {
			return interval
		}
		return printProgressNotifyDelay
	}
	delay := time.Until(s.lastStatNotify.Add(interval))
	if delay < printProgressNotifyDelay {
		return printProgressNotifyDelay
	}
	return delay
}

// PrinterStats returns a copy of the stored printer stats.
func (s *Session) PrinterStats() map[string]PrinterStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]PrinterStat, len(s.stats))
	for id, stat := range s.stats {
		if stat.Expired() {
			continue
		}
		stat.Raw = bytes.Clone(stat.Raw)
		stat.PrintPercent = copyFloat(stat.PrintPercent)
		stat.PrintMinutesLeft = copyFloat(stat.PrintMinutesLeft)
		stat.Heaters = copyHeaters(stat.Heaters)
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

// SetStore installs the store Run feeds.
func (s *Session) SetStore(store Store) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store = store
}

// SetRefetch remains so existing callers compile. The session does not refetch.
func (s *Session) SetRefetch(func(context.Context)) {}

// SetConnectRetryInterval overrides the production connect-retry interval for tests.
func (s *Session) SetConnectRetryInterval(interval time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connectRetry = interval
}

// Run connects to the broker and feeds entity messages to the store.
// It returns ctx.Err() when ctx is canceled. A dial error is retried until then.
func (s *Session) Run(ctx context.Context, dialer mqtt.OpenConnectionFunc) error {
	for {
		s.runConnection(ctx, dialer)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.connectRetryInterval()):
		}
	}
}

// A fresh client, context and inbox per attempt keep late callbacks out of
// subsequent generations. Only this loop forwards messages into shared state.
func (s *Session) runConnection(parent context.Context, dialer mqtt.OpenConnectionFunc) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	type delivery struct {
		message mqtt.Message
		barrier chan struct{}
	}
	inbox := make(chan delivery, 1024)
	opts := mqtt.NewClientOptions()
	opts.AddBroker(s.cfg.DialURL)
	opts.SetClientID(s.cfg.ClientID)
	opts.SetUsername(s.cfg.Username)
	opts.SetPassword(s.cfg.Password)
	opts.SetCleanSession(s.cfg.CleanSession)
	opts.SetAutoReconnect(false)
	opts.SetConnectRetry(false)
	opts.SetOrderMatters(true)
	opts.SetConnectionLostHandler(func(_ mqtt.Client, _ error) { cancel() })
	opts.SetDefaultPublishHandler(func(_ mqtt.Client, message mqtt.Message) {
		select {
		case <-ctx.Done():
		case inbox <- delivery{message: message}:
		default:
			// A gap would make the snapshot unsafe. Recover on a fresh connection.
			cancel()
		}
	})
	if dialer != nil {
		opts.SetCustomOpenConnectionFn(dialer)
	}
	client := mqtt.NewClient(opts)
	token := client.Connect()
	defer client.Disconnect(0)
	select {
	case <-ctx.Done():
		return
	case <-token.Done():
	}
	if err := token.Error(); err != nil {
		slog.Error("mqtt: dial failed", "error", err)
		return
	}
	store := s.currentStore()
	if store != nil {
		defer store.ConnectionLost()
	}
	defer s.clearStats()
	if !s.subscribe(ctx, client) || ctx.Err() != nil || !client.IsConnectionOpen() {
		slog.Warn("mqtt: subscription incomplete")
		cancel()
		return
	}
	if store != nil {
		// Place a marker behind all messages received during subscription
		// and REST loading. Commit only after the ordered loop forwards them.
		if synced, ok := store.(interface{ ConnectedAfterDrain(context.Context, func()) }); ok {
			go synced.ConnectedAfterDrain(ctx, func() {
				done := make(chan struct{})
				select {
				case <-ctx.Done():
					return
				case inbox <- delivery{barrier: done}:
				}
				select {
				case <-ctx.Done():
				case <-done:
				}
			})
		} else {
			go store.Connected(ctx)
		}
	}
	defer func() {
		if parent.Err() == nil {
			slog.Warn("mqtt: stream interrupted, reconnecting")
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-inbox:
			if item.barrier != nil {
				close(item.barrier)
				continue
			}
			message := item.message
			if ctx.Err() != nil {
				return
			}
			s.handleMessage(message.Topic(), message.Payload())
		}
	}
}

func (s *Session) connectRetryInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connectRetry > 0 {
		return s.connectRetry
	}
	return defaultConnectRetryInterval
}

func (s *Session) subscribe(ctx context.Context, client mqtt.Client) bool {
	filters := make(map[string]byte, len(s.cfg.Subscriptions))
	for _, sub := range s.cfg.Subscriptions {
		filters[sub.Topic] = sub.QoS
	}
	token := client.SubscribeMultiple(filters, nil)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(30 * time.Second):
		return false
	case <-token.Done():
	}
	ack, ok := token.(*mqtt.SubscribeToken)
	if !ok || token.Error() != nil {
		return false
	}
	grants := ack.Result()
	for topic, requested := range filters {
		if granted, ok := grants[topic]; !ok || granted > requested || granted > 2 {
			return false
		}
	}
	return true
}

func (s *Session) currentStore() Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

func (s *Session) handleMessage(topic string, payload []byte) {
	switch s.ClassifyMessage(topic, payload) {
	case MessageEntity:
		if store := s.currentStore(); store != nil {
			store.Enqueue(topic, payload)
		}
	case MessageDrop:
		slog.Warn("mqtt: dropped message", "topic", topic)
	case MessageNone:
	}
}

func parsePrinterStat(payload []byte) (PrinterStat, bool) {
	if len(payload) == 0 {
		return PrinterStat{}, false
	}
	var body struct {
		PrinterID  string `json:"printerId"`
		State      string `json:"state"`
		IsOnline   *bool  `json:"isOnline"`
		ReceivedAt string `json:"receivedAt"`
		ExpiresAt  string `json:"expiresAt"`
		Data       struct {
			Temperatures json.RawMessage `json:"temperatures"`
			Temps        json.RawMessage `json:"temps"`
			Lights       json.RawMessage `json:"lights"`
			Print        struct {
				Percent       *float64 `json:"percent"`
				TimeRemaining *float64 `json:"timeRemaining"`
				PrintJobID    string   `json:"printJobId"`
				TaskName      string   `json:"taskName"`
			} `json:"print"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.PrinterID == "" {
		return PrinterStat{}, false
	}
	return PrinterStat{
		PrinterID:        body.PrinterID,
		State:            body.State,
		IsOnline:         body.IsOnline != nil && *body.IsOnline,
		onlineKnown:      body.IsOnline != nil,
		ReceivedAt:       body.ReceivedAt,
		ExpiresAt:        body.ExpiresAt,
		PrintJobID:       body.Data.Print.PrintJobID,
		TaskName:         body.Data.Print.TaskName,
		PrintPercent:     copyFloat(body.Data.Print.Percent),
		PrintMinutesLeft: copyFloat(body.Data.Print.TimeRemaining),
		Heaters:          parseHeaters(body.Data.Temperatures, body.Data.Temps),
		ChamberLight:     parseChamberLight(body.Data.Lights),
		Raw:              bytes.Clone(payload),
	}, true
}

func parseHeaters(temperatures, temps json.RawMessage) []Heater {
	if temperatures != nil {
		return heatersFromTemperatures(temperatures)
	}
	return heatersFromTemps(temps)
}

func heatersFromTemperatures(raw json.RawMessage) []Heater {
	var readings map[string]struct {
		Current *float64 `json:"current"`
		Target  *float64 `json:"target"`
	}
	if err := json.Unmarshal(raw, &readings); err != nil {
		return nil
	}
	heaters := make([]Heater, 0, len(readings))
	for key, reading := range readings {
		kind, index, ok := parseHeaterKey(key)
		if !ok || (reading.Current == nil && reading.Target == nil) {
			continue
		}
		heaters = append(heaters, Heater{
			Kind:    kind,
			Index:   index,
			Current: copyFloat(reading.Current),
			Target:  copyFloat(reading.Target),
		})
	}
	sortHeaters(heaters)
	if len(heaters) == 0 {
		return nil
	}
	return heaters
}

func heatersFromTemps(raw json.RawMessage) []Heater {
	if len(raw) == 0 {
		return nil
	}
	var temps struct {
		NozzleTemp        *float64 `json:"nozzleTemp"`
		NozzleTempTarget  *float64 `json:"nozzleTempTarget"`
		BedTemp           *float64 `json:"bedTemp"`
		BedTempTarget     *float64 `json:"bedTempTarget"`
		ChamberTemp       *float64 `json:"chamberTemp"`
		ChamberTempTarget *float64 `json:"chamberTempTarget"`
	}
	if err := json.Unmarshal(raw, &temps); err != nil {
		return nil
	}
	heaters := appendHeater(nil, "nozzle", 0, temps.NozzleTemp, temps.NozzleTempTarget)
	heaters = appendHeater(heaters, "bed", 0, temps.BedTemp, temps.BedTempTarget)
	heaters = appendHeater(heaters, "chamber", 0, temps.ChamberTemp, temps.ChamberTempTarget)
	return heaters
}

func appendHeater(heaters []Heater, kind string, index int, current, target *float64) []Heater {
	if current == nil && target == nil {
		return heaters
	}
	return append(heaters, Heater{
		Kind:    kind,
		Index:   index,
		Current: copyFloat(current),
		Target:  copyFloat(target),
	})
}

func parseHeaterKey(key string) (string, int, bool) {
	kind, indexText, ok := strings.Cut(key, "_")
	if !ok || indexText == "" {
		return "", 0, false
	}
	switch kind {
	case "nozzle", "bed", "chamber":
	default:
		return "", 0, false
	}
	for _, r := range indexText {
		if r < '0' || r > '9' {
			return "", 0, false
		}
	}
	index, err := strconv.Atoi(indexText)
	if err != nil {
		return "", 0, false
	}
	return kind, index, true
}

func sortHeaters(heaters []Heater) {
	sort.Slice(heaters, func(i, j int) bool {
		left, right := heaterKindRank(heaters[i].Kind), heaterKindRank(heaters[j].Kind)
		if left != right {
			return left < right
		}
		return heaters[i].Index < heaters[j].Index
	})
}

func heaterKindRank(kind string) int {
	switch kind {
	case "nozzle":
		return 0
	case "bed":
		return 1
	default:
		return 2
	}
}

func parseChamberLight(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var lights map[string]json.RawMessage
	if err := json.Unmarshal(raw, &lights); err != nil {
		return ""
	}
	if value, ok := lights["light_chamber"]; ok {
		return chamberLightValue(value)
	}
	if value, ok := lights["chamber"]; ok {
		return chamberLightValue(value)
	}
	return ""
}

func chamberLightValue(raw json.RawMessage) string {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	if value == "on" || value == "off" {
		return value
	}
	return ""
}

func copyHeaters(heaters []Heater) []Heater {
	if heaters == nil {
		return nil
	}
	out := make([]Heater, len(heaters))
	for i, heater := range heaters {
		heater.Current = copyFloat(heater.Current)
		heater.Target = copyFloat(heater.Target)
		out[i] = heater
	}
	return out
}

func copyFloat(v *float64) *float64 {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}
