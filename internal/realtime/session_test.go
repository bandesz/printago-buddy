package realtime_test

import (
	"regexp"
	"testing"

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
