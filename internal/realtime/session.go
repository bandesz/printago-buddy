// Package realtime holds the Printago MQTT session.
package realtime

import (
	"crypto/rand"
	"encoding/hex"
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
