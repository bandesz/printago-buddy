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
