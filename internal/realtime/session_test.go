package realtime_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
		const want = "wss://realtime.printago.io"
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
			if got := s.ClassifyMessage(topic, body); got != realtime.MessageEntity {
				t.Errorf("%s class = %v, want entity", topic, got)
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
		if got == realtime.MessageEntity {
			t.Fatal("parts topic classified as an entity")
		}
		stats := s.PrinterStats()
		if _, ok := stats["p9"]; ok || len(stats) != 1 || stats["p1"].PrinterID != "p1" {
			t.Errorf("stats = %+v, want p1 only", stats)
		}
	})
}

func TestPrintProgressNotify(t *testing.T) {
	s := testSession()
	var calls atomic.Int32
	s.SetPrintProgressNotify(func() { calls.Add(1) })
	topic := "stores/store-42/printer-stats/p1"
	first := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":200},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
	same := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":210},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
	next := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"print":{"percent":9,"timeRemaining":110,"printJobId":"job-run"}}}`)
	s.ClassifyMessage(topic, first)
	s.ClassifyMessage(topic, same)
	waitForCalls(t, &calls, 1)
	if got := calls.Load(); got != 1 {
		t.Fatalf("notify calls = %d, want 1 after a repeated percent", got)
	}
	s.ClassifyMessage(topic, next)
	waitForCalls(t, &calls, 2)
	if got := calls.Load(); got != 2 {
		t.Fatalf("notify calls = %d, want 2 after the percent changes", got)
	}
	if got := s.PrinterStats()["p1"].Sequence; got != 3 {
		t.Fatalf("Sequence = %d, want 3 after three stored stats", got)
	}
}

func TestPrinterStatNotifyInterval(t *testing.T) {
	const topic = "stores/store-42/printer-stats/p1"

	t.Run("progress does not also schedule a stat callback", func(t *testing.T) {
		s := testSession()
		var calls atomic.Int32
		s.SetPrintProgressNotify(func() { calls.Add(1) })
		s.SetStatNotifyInterval(150 * time.Millisecond)
		payload := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":200},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
		s.ClassifyMessage(topic, payload)
		time.Sleep(450 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("notify calls = %d, want 1 for a progress change that also sets a heater", got)
		}
	})

	t.Run("short interval counts a temperature change", func(t *testing.T) {
		s := testSession()
		var calls atomic.Int32
		var mu sync.Mutex
		var temps []float64
		s.SetPrintProgressNotify(func() {
			stat := s.PrinterStats()["p1"]
			var temp float64
			if len(stat.Heaters) > 0 && stat.Heaters[0].Current != nil {
				temp = *stat.Heaters[0].Current
			}
			mu.Lock()
			temps = append(temps, temp)
			mu.Unlock()
			calls.Add(1)
		})
		s.SetStatNotifyInterval(250 * time.Millisecond)
		first := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":200},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
		warmer := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":210},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
		latest := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":220},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
		s.ClassifyMessage(topic, first)
		s.ClassifyMessage(topic, warmer)
		s.ClassifyMessage(topic, latest)
		waitForCalls(t, &calls, 2)
		if got := calls.Load(); got != 2 {
			t.Fatalf("notify calls = %d, want 2 when the stat interval is shorter than the wait", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(temps) != 2 || temps[0] != 220 || temps[1] != 220 {
			t.Fatalf("callback temps = %v, want the latest nozzle temp 220 on both calls", temps)
		}
	})

	t.Run("same heaters and chamber light do not schedule", func(t *testing.T) {
		s := testSession()
		var calls atomic.Int32
		s.SetPrintProgressNotify(func() { calls.Add(1) })
		s.SetStatNotifyInterval(300 * time.Millisecond)
		first := []byte(`{"printerId":"p1","state":"printing","receivedAt":"t1","data":{"temps":{"nozzleTemp":200,"bedTemp":50},"lights":{"chamber":"on"}}}`)
		same := []byte(`{"printerId":"p1","state":"printing","receivedAt":"t2","data":{"temps":{"nozzleTemp":200,"bedTemp":50},"lights":{"light_chamber":"on"}}}`)
		s.ClassifyMessage(topic, first)
		waitForCalls(t, &calls, 1)
		if got := calls.Load(); got != 1 {
			t.Fatalf("notify calls = %d, want 1 for the first heater and light", got)
		}
		s.ClassifyMessage(topic, same)
		time.Sleep(500 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("notify calls = %d, want 1 after the same heaters and chamber light", got)
		}
		changed := []byte(`{"printerId":"p1","state":"printing","receivedAt":"t3","data":{"temps":{"nozzleTemp":200,"bedTemp":50},"lights":{"chamber":"off"}}}`)
		s.ClassifyMessage(topic, changed)
		waitForCalls(t, &calls, 2)
		if got := calls.Load(); got != 2 {
			t.Fatalf("notify calls = %d, want 2 after the chamber light changes", got)
		}
	})

	t.Run("next stat waits until the interval", func(t *testing.T) {
		s := testSession()
		interval := 500 * time.Millisecond
		var calls atomic.Int32
		var mu sync.Mutex
		var marks []time.Time
		s.SetPrintProgressNotify(func() {
			mu.Lock()
			marks = append(marks, time.Now())
			mu.Unlock()
			calls.Add(1)
		})
		s.SetStatNotifyInterval(interval)
		first := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":180},"lights":{"chamber":"off"}}}`)
		coalesced := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":185},"lights":{"chamber":"off"}}}`)
		progress := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":185},"lights":{"chamber":"off"},"print":{"percent":4,"timeRemaining":40,"printJobId":"job-1"}}}`)
		next := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":190},"lights":{"chamber":"off"},"print":{"percent":4,"timeRemaining":40,"printJobId":"job-1"}}}`)
		started := time.Now()
		s.ClassifyMessage(topic, first)
		s.ClassifyMessage(topic, coalesced)
		waitForCalls(t, &calls, 1)
		if got := calls.Load(); got != 1 {
			t.Fatalf("notify calls = %d, want 1 after coalesced heater updates", got)
		}
		if time.Since(started) > 400*time.Millisecond {
			t.Fatalf("first stat notify took %s, want the 200ms coalesce", time.Since(started))
		}
		stat := mustPrinterStat(t, s, "p1")
		if len(stat.Heaters) == 0 || stat.Heaters[0].Current == nil || *stat.Heaters[0].Current != 185 {
			t.Fatalf("nozzle = %s, want 185 from the coalesced update", formatHeaters(stat.Heaters))
		}
		s.ClassifyMessage(topic, progress)
		waitForCalls(t, &calls, 2)
		s.ClassifyMessage(topic, next)
		waitForCalls(t, &calls, 3)
		if got := calls.Load(); got != 3 {
			t.Fatalf("notify calls = %d, want 3", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(marks) != 3 {
			t.Fatalf("marks = %d, want 3", len(marks))
		}
		gap := marks[2].Sub(marks[0])
		if gap < interval-50*time.Millisecond {
			t.Fatalf("second stat fired after %s, want at least %s", gap, interval)
		}
		if gap > interval+120*time.Millisecond {
			t.Fatalf("second stat fired after %s, want %s after the previous stat fire", gap, interval)
		}
	})
}

func waitForCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPrinterStatPrintProgress(t *testing.T) {
	s := testSession()
	payload := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"temps":{"nozzleTemp":220},"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"}}}`)
	if got := s.ClassifyMessage("stores/store-42/printer-stats/p1", payload); got == realtime.MessageDrop {
		t.Fatal("printer-stats payload with print progress was dropped")
	}
	stat, ok := s.PrinterStats()["p1"]
	if !ok {
		t.Fatal("PrinterStats() missing p1")
	}
	if stat.PrintPercent == nil || *stat.PrintPercent != 8 {
		t.Fatalf("PrintPercent = %v, want 8", stat.PrintPercent)
	}
	if stat.PrintMinutesLeft == nil || *stat.PrintMinutesLeft != 118 {
		t.Fatalf("PrintMinutesLeft = %v, want 118", stat.PrintMinutesLeft)
	}
	if stat.PrintJobID != "job-run" {
		t.Fatalf("PrintJobID = %q, want job-run", stat.PrintJobID)
	}
}

func TestParsePrinterStatTemperatures(t *testing.T) {
	const topic = "stores/store-42/printer-stats/p1"

	t.Run("temperatures and light_chamber", func(t *testing.T) {
		s := testSession()
		payload := []byte(`{
			"printerId":"p1",
			"state":"RUNNING",
			"isOnline":true,
			"data":{
				"print":{"percent":8,"timeRemaining":118,"printJobId":"job-run"},
				"temperatures":{
					"chamber_0":{"current":35.5,"target":40},
					"bed_0":{"current":60,"target":null},
					"bed_1":{},
					"chamber_1":{"current":null,"target":null},
					"unknown":{"current":1,"target":2},
					"fan_0":{"current":9,"target":9},
					"nozzle":{"current":1,"target":1},
					"nozzle_1":{"target":200},
					"nozzle_0":{"current":210.5,"target":220}
				},
				"temps":{"nozzleTemp":1,"nozzleTempTarget":2,"bedTemp":3,"bedTempTarget":4,"chamberTemp":5,"chamberTempTarget":6},
				"lights":{"light_chamber":"on","chamber":"off","light_work":"off"}
			}
		}`)
		if got := s.ClassifyMessage(topic, payload); got == realtime.MessageDrop {
			t.Fatal("printer-stats payload was dropped")
		}
		stat := mustPrinterStat(t, s, "p1")
		if stat.PrintPercent == nil || *stat.PrintPercent != 8 {
			t.Fatalf("PrintPercent = %v, want 8", stat.PrintPercent)
		}
		if stat.PrintMinutesLeft == nil || *stat.PrintMinutesLeft != 118 {
			t.Fatalf("PrintMinutesLeft = %v, want 118", stat.PrintMinutesLeft)
		}
		if stat.PrintJobID != "job-run" {
			t.Fatalf("PrintJobID = %q, want job-run", stat.PrintJobID)
		}
		if stat.ChamberLight != "on" {
			t.Fatalf("ChamberLight = %q, want on", stat.ChamberLight)
		}
		if stat.Sequence != 1 {
			t.Fatalf("Sequence = %d, want 1 for the first stored stat", stat.Sequence)
		}
		assertHeaters(t, stat.Heaters, []realtime.Heater{
			{Kind: "nozzle", Index: 0, Current: floatPtr(210.5), Target: floatPtr(220)},
			{Kind: "nozzle", Index: 1, Current: nil, Target: floatPtr(200)},
			{Kind: "bed", Index: 0, Current: floatPtr(60), Target: nil},
			{Kind: "chamber", Index: 0, Current: floatPtr(35.5), Target: floatPtr(40)},
		})
		assertHeaterCopies(t, s, "p1")
	})

	t.Run("empty temperatures ignores temps", func(t *testing.T) {
		s := testSession()
		payload := []byte(`{"printerId":"p1","data":{"temperatures":{},"temps":{"nozzleTemp":200,"nozzleTempTarget":210,"bedTemp":50,"bedTempTarget":60,"chamberTemp":30,"chamberTempTarget":40}}}`)
		s.ClassifyMessage(topic, payload)
		stat := mustPrinterStat(t, s, "p1")
		if len(stat.Heaters) != 0 {
			t.Fatalf("Heaters = %s, want none when temperatures is empty", formatHeaters(stat.Heaters))
		}
	})

	t.Run("null temperatures ignores temps", func(t *testing.T) {
		s := testSession()
		payload := []byte(`{"printerId":"p1","data":{"temperatures":null,"temps":{"nozzleTemp":200,"nozzleTempTarget":210}}}`)
		s.ClassifyMessage(topic, payload)
		stat := mustPrinterStat(t, s, "p1")
		if len(stat.Heaters) != 0 {
			t.Fatalf("Heaters = %s, want none when temperatures is null", formatHeaters(stat.Heaters))
		}
	})

	t.Run("temps when temperatures is missing", func(t *testing.T) {
		s := testSession()
		payload := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":201,"nozzleTempTarget":211,"bedTemp":51,"bedTempTarget":61,"chamberTemp":31,"chamberTempTarget":41,"nozzleTemp2":999},"lights":{"light_work":"on","work":"on"}}}`)
		s.ClassifyMessage(topic, payload)
		stat := mustPrinterStat(t, s, "p1")
		if stat.ChamberLight != "" {
			t.Fatalf("ChamberLight = %q, want empty when only work lights are set", stat.ChamberLight)
		}
		assertHeaters(t, stat.Heaters, []realtime.Heater{
			{Kind: "nozzle", Index: 0, Current: floatPtr(201), Target: floatPtr(211)},
			{Kind: "bed", Index: 0, Current: floatPtr(51), Target: floatPtr(61)},
			{Kind: "chamber", Index: 0, Current: floatPtr(31), Target: floatPtr(41)},
		})
		assertHeaterCopies(t, s, "p1")
	})

	t.Run("temps keeps a heater when one value is missing", func(t *testing.T) {
		s := testSession()
		payload := []byte(`{"printerId":"p1","data":{"temps":{"nozzleTemp":null,"nozzleTempTarget":180,"bedTemp":45,"chamberTemp":null}}}`)
		s.ClassifyMessage(topic, payload)
		stat := mustPrinterStat(t, s, "p1")
		assertHeaters(t, stat.Heaters, []realtime.Heater{
			{Kind: "nozzle", Index: 0, Target: floatPtr(180)},
			{Kind: "bed", Index: 0, Current: floatPtr(45)},
		})
	})

	t.Run("chamber light", func(t *testing.T) {
		cases := []struct {
			name   string
			lights string
			want   string
		}{
			{name: "light_chamber off", lights: `"lights":{"light_chamber":"off","chamber":"on"}`, want: "off"},
			{name: "chamber fallback on", lights: `"lights":{"chamber":"on","light_work":"off"}`, want: "on"},
			{name: "chamber fallback off", lights: `"lights":{"chamber":"off","work":"on"}`, want: "off"},
			{name: "invalid light_chamber", lights: `"lights":{"light_chamber":"ON","chamber":"on"}`, want: ""},
			{name: "invalid chamber", lights: `"lights":{"chamber":"true"}`, want: ""},
			{name: "empty light_chamber", lights: `"lights":{"light_chamber":""}`, want: ""},
			{name: "boolean light_chamber", lights: `"lights":{"light_chamber":true,"chamber":"off"}`, want: ""},
			{name: "light_work only", lights: `"lights":{"light_work":"on"}`, want: ""},
			{name: "work only", lights: `"lights":{"work":"off"}`, want: ""},
			{name: "missing lights", lights: "", want: ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := testSession()
				payload := []byte(`{"printerId":"p1","data":{` + tc.lights + `}}`)
				s.ClassifyMessage(topic, payload)
				stat := mustPrinterStat(t, s, "p1")
				if stat.ChamberLight != tc.want {
					t.Fatalf("ChamberLight = %q, want %q", stat.ChamberLight, tc.want)
				}
			})
		}
	})
}

func mustPrinterStat(t *testing.T, s *realtime.Session, id string) realtime.PrinterStat {
	t.Helper()
	stat, ok := s.PrinterStats()[id]
	if !ok {
		t.Fatalf("PrinterStats() missing %s", id)
	}
	return stat
}

func assertHeaters(t *testing.T, got, want []realtime.Heater) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Heaters = %s, want %s", formatHeaters(got), formatHeaters(want))
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || got[i].Index != want[i].Index || !sameTestFloat(got[i].Current, want[i].Current) || !sameTestFloat(got[i].Target, want[i].Target) {
			t.Fatalf("Heaters[%d] = %s, want %s", i, formatHeater(got[i]), formatHeater(want[i]))
		}
	}
}

func assertHeaterCopies(t *testing.T, s *realtime.Session, id string) {
	t.Helper()
	first := mustPrinterStat(t, s, id)
	second := mustPrinterStat(t, s, id)
	if len(first.Heaters) == 0 || first.Heaters[0].Current == nil || first.Heaters[0].Target == nil {
		t.Fatal("copy check needs a heater with current and target")
	}
	*first.Heaters[0].Current = -1
	*first.Heaters[0].Target = -2
	first.Heaters[0].Kind = "changed"
	if second.Heaters[0].Kind == "changed" || *second.Heaters[0].Current == -1 || *second.Heaters[0].Target == -2 {
		t.Fatal("PrinterStats copies share heater pointers or the heaters slice")
	}
	stored := mustPrinterStat(t, s, id)
	if stored.Heaters[0].Kind == "changed" || *stored.Heaters[0].Current == -1 || *stored.Heaters[0].Target == -2 {
		t.Fatal("PrinterStats copies alias the stored heaters")
	}
}

func sameTestFloat(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func formatHeaters(heaters []realtime.Heater) string {
	if len(heaters) == 0 {
		return "none"
	}
	parts := make([]string, len(heaters))
	for i, heater := range heaters {
		parts[i] = formatHeater(heater)
	}
	return strings.Join(parts, "; ")
}

func formatHeater(heater realtime.Heater) string {
	return fmt.Sprintf("%s_%d current=%s target=%s", heater.Kind, heater.Index, formatFloatPtr(heater.Current), formatFloatPtr(heater.Target))
}

func formatFloatPtr(v *float64) string {
	if v == nil {
		return "nil"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func floatPtr(v float64) *float64 {
	return &v
}

func TestPrinterStatTaskName(t *testing.T) {
	s := testSession()
	payload := []byte(`{"printerId":"p1","state":"RUNNING","isOnline":true,"data":{"print":{"percent":35,"timeRemaining":163,"taskName":"Bottom_plate_2"}}}`)
	if got := s.ClassifyMessage("stores/store-42/printer-stats/p1", payload); got == realtime.MessageDrop {
		t.Fatal("printer stat with a task name was dropped")
	}
	stat := s.PrinterStats()["p1"]
	if stat.TaskName != "Bottom_plate_2" {
		t.Fatalf("TaskName = %q, want Bottom_plate_2", stat.TaskName)
	}
	if stat.PrintJobID != "" {
		t.Fatalf("PrintJobID = %q, want empty when the print has no Printago job", stat.PrintJobID)
	}
}

func TestPrinterStats(t *testing.T) {
	s := testSession()
	payload := []byte(`{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}`)
	if got := s.ClassifyMessage("stores/store-42/printer-stats/p1", payload); got == realtime.MessageEntity || got == realtime.MessageDrop {
		t.Fatalf("ClassifyMessage() = %v, want a stored printer stat", got)
	}

	stat, ok := s.PrinterStats()["p1"]
	if !ok {
		t.Fatal("PrinterStats() missing p1")
	}
	if stat.PrinterID != "p1" || stat.State != "printing" || !stat.IsOnline || stat.ReceivedAt != "t1" || stat.ExpiresAt != "t2" {
		t.Errorf("stat = %+v, want the printer-stats payload", stat)
	}
	if stat.Sequence != 1 {
		t.Errorf("Sequence = %d, want 1 for the first stored stat", stat.Sequence)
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
	if stats["p1"].Sequence != 2 {
		t.Errorf("p1 Sequence = %d, want 2 after the second stored stat", stats["p1"].Sequence)
	}
	if stats["p2"].PrinterID != "p2" || stats["p2"].State != "printing" || !stats["p2"].IsOnline {
		t.Errorf("p2 = %+v, want the p2 payload kept beside p1", stats["p2"])
	}
	if stats["p2"].Sequence != 1 {
		t.Errorf("p2 Sequence = %d, want 1 for that printer's first stored stat", stats["p2"].Sequence)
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

func TestBrokerTLSConfig(t *testing.T) {
	s := testSession()
	var mu sync.Mutex
	var saw bool
	var server string
	var tlsSet bool
	dialer := func(uri *url.URL, opts mqtt.ClientOptions) (net.Conn, error) {
		mu.Lock()
		saw = true
		if uri != nil {
			server = uri.String()
		}
		tlsSet = opts.TLSConfig != nil
		mu.Unlock()
		return nil, errors.New("dial failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := goRun(t, ctx, cancel, s, dialer)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := saw
		mu.Unlock()
		if ok {
			break
		}
		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before dial", err)
		default:
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !saw {
		t.Fatal("timed out waiting for dial")
	}
	const want = "wss://realtime.printago.io"
	if server != want {
		t.Errorf("broker = %q, want %q", server, want)
	}
	if tlsSet {
		t.Error("clientOptions TLSConfig is set, want nil so the dial verifies the server certificate")
	}
}

func TestStreamGeneration(t *testing.T) {
	for _, failure := range []string{"reject", "short", "drop"} {
		t.Run(failure, func(t *testing.T) {
			s := testSession()
			s.SetConnectRetryInterval(10 * time.Millisecond)
			broker := newFakeBroker(t, nil)
			broker.firstAck = failure
			store := &recordingStore{broker: broker}
			s.SetStore(store)
			ctx, cancel := context.WithCancel(t.Context())
			errCh := goRun(t, ctx, cancel, s, broker.dial)
			waitConnected(t, errCh, store, 1)
			if got := store.subsAtConnect(); len(got) != 1 || got[0] != 2 {
				t.Fatalf("snapshot started on subscription attempts %v, want only 2", got)
			}
		})
	}
	t.Run("snapshotLoss", func(t *testing.T) {
		s := testSession()
		s.SetConnectRetryInterval(10 * time.Millisecond)
		broker := newFakeBroker(t, nil)
		store := &loadingStore{}
		s.SetStore(store)
		ctx, cancel := context.WithCancel(t.Context())
		opts := make(chan mqtt.ClientOptions, 2)
		errCh := goRun(t, ctx, cancel, s, func(uri *url.URL, options mqtt.ClientOptions) (net.Conn, error) {
			opts <- options
			return broker.dial(uri, options)
		})
		waitConnected(t, errCh, &store.recordingStore, 1)
		broker.closeServer()
		waitLost(t, errCh, &store.recordingStore, 1)
		waitConnected(t, errCh, &store.recordingStore, 2)
		old := <-opts
		old.OnConnectionLost(nil, errors.New("late loss"))
		old.DefaultPublishHandler(nil, lateMessage{})
		if store.lostCount() != 1 || len(store.enqueues()) != 0 {
			t.Fatal("late callbacks reached the new generation")
		}
		contexts := store.contexts()
		if contexts[0].Err() == nil || contexts[1].Err() != nil {
			t.Fatal("only the obsolete snapshot should be canceled")
		}
	})
	t.Run("ordered", func(t *testing.T) {
		s := testSession()
		broker := newFakeBroker(t, nil)
		for i := range 200 {
			broker.pubs = append(broker.pubs, mqttPub{topic: "stores/store-42/entities/print_jobs", payload: []byte(strconv.Itoa(i))})
		}
		store := &recordingStore{}
		s.SetStore(store)
		ctx, cancel := context.WithCancel(t.Context())
		errCh := goRun(t, ctx, cancel, s, broker.dial)
		waitConnected(t, errCh, store, 1)
		waitEnqueues(t, store, len(broker.pubs))
		for i, m := range store.enqueues() {
			if string(m.payload) != strconv.Itoa(i) {
				t.Fatalf("delivery %d = %s", i, m.payload)
			}
		}
	})
}

type lateMessage struct{ mqtt.Message }

func (lateMessage) Topic() string   { return "stores/store-42/entities/print_jobs" }
func (lateMessage) Payload() []byte { return []byte("obsolete") }

type loadingStore struct{ recordingStore }

func (s *loadingStore) Connected(ctx context.Context) {
	s.recordingStore.Connected(ctx)
	<-ctx.Done()
}

func TestSessionRun(t *testing.T) {
	logs := captureLogs(t)
	const storeID = "store-42"
	const printerStatsTopic = "stores/store-42/printer-stats/p1"
	const partsTopic = "stores/store-42/entities/parts"
	printing := []byte(`{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}`)
	wantTopics := subscriptionTopics(storeID)

	t.Run("entityEnqueue", func(t *testing.T) {
		rec := &callRecorder{}
		store := &recordingStore{}
		s := testSession()
		s.SetRefetch(rec.refetch)
		s.SetStore(store)

		jobPayload := []byte(`{"id":"job1"}`)
		printerPayload := []byte(`{"id":"printer1"}`)
		broker := newFakeBroker(t, nil)
		broker.pubs = []mqttPub{
			{topic: "stores/store-42/entities/print_jobs", payload: jobPayload},
			{topic: partsTopic, payload: []byte(`{"id":"part1"}`)},
			{topic: "stores/store-42/entities/printers", payload: printerPayload},
		}
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before entity messages were written", err)
		case <-broker.published:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for entity messages to be written")
		}
		waitEnqueues(t, store, 2)
		time.Sleep(50 * time.Millisecond)

		got := store.enqueues()
		if len(got) != 2 {
			t.Fatalf("enqueues = %d, want one Enqueue per entity message and none for parts", len(got))
		}
		byTopic := make(map[string]string, len(got))
		for _, msg := range got {
			if msg.topic == partsTopic {
				t.Fatalf("enqueued %s", partsTopic)
			}
			byTopic[msg.topic] = string(msg.payload)
		}
		if byTopic["stores/store-42/entities/print_jobs"] != string(jobPayload) {
			t.Fatalf("print_jobs payload = %s, want %s", byTopic["stores/store-42/entities/print_jobs"], jobPayload)
		}
		if byTopic["stores/store-42/entities/printers"] != string(printerPayload) {
			t.Fatalf("printers payload = %s, want %s", byTopic["stores/store-42/entities/printers"], printerPayload)
		}
		if calls := rec.snapshot(); len(calls) != 0 {
			t.Fatalf("calls = %v, want no invalidate or refetch", calls)
		}
	})

	t.Run("printerStats", func(t *testing.T) {
		rec := &callRecorder{}
		store := &recordingStore{}
		s := testSession()
		s.SetRefetch(rec.refetch)
		s.SetStore(store)

		second := []byte(`{"printerId":"p1","state":"idle","isOnline":false,"receivedAt":"t3","expiresAt":"t4"}`)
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
		if err := broker.publish(mqttPub{topic: printerStatsTopic, payload: second}); err != nil {
			t.Fatalf("publish replacement stat: %v", err)
		}
		waitStat(t, s, "p1", "idle")
		stat := s.PrinterStats()["p1"]
		if stat.State != "idle" || stat.PrinterID != "p1" || stat.IsOnline || stat.ReceivedAt != "t3" || stat.ExpiresAt != "t4" {
			t.Fatalf("stat = %+v, want the later printer-stats payload to replace p1", stat)
		}
		time.Sleep(50 * time.Millisecond)
		if got := store.enqueues(); len(got) != 0 {
			t.Fatalf("enqueues = %+v, want printer-stats kept off the store", got)
		}
		if got := rec.snapshot(); len(got) != 0 {
			t.Fatalf("calls = %v, want no invalidate or refetch for printer-stats", got)
		}
	})

	t.Run("connectedAfterSubscribe", func(t *testing.T) {
		type runKey struct{}
		store := &recordingStore{}
		s := testSession()
		s.SetStore(store)
		broker := newFakeBroker(t, nil)
		store.broker = broker
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), runKey{}, "session"))
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		waitConnected(t, errCh, store, 1)
		ctxs := store.contexts()
		if len(ctxs) != 1 || ctxs[0].Value(runKey{}) != "session" {
			t.Fatalf("Connected context value = %v, want the Run context", ctxs)
		}
		if subs := store.subsAtConnect(); len(subs) != 1 || subs[0] < 1 {
			t.Fatalf("subscribe packets at Connected = %v, want Connected after subscribe", subs)
		}
		if store.lostCount() != 0 {
			t.Fatalf("ConnectionLost count = %d, want 0 before the connection drops", store.lostCount())
		}
	})

	t.Run("connectionLost", func(t *testing.T) {
		store := &recordingStore{}
		s := testSession()
		s.SetStore(store)
		broker := newFakeBroker(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		waitConnected(t, errCh, store, 1)
		if store.lostCount() != 0 {
			t.Fatalf("ConnectionLost count = %d before the drop", store.lostCount())
		}
		s.ClassifyMessage(printerStatsTopic, printing)
		waitStat(t, s, "p1", "printing")
		broker.closeServer()
		waitLost(t, errCh, store, 1)
		if len(s.PrinterStats()) != 0 {
			t.Fatal("prior session stats survived disconnect")
		}
		s.ClassifyMessage(printerStatsTopic, printing)
		if got := s.PrinterStats()["p1"].Sequence; got != 2 {
			t.Fatalf("sequence after recovery = %d", got)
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
		var recordedServer string
		dialer := func(uri *url.URL, opts mqtt.ClientOptions) (net.Conn, error) {
			mu.Lock()
			if dials.Load() == 0 {
				recordedAuto = opts.AutoReconnect
				recordedRetry = opts.ConnectRetry
				recordedClean = opts.CleanSession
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
		gotServer := recordedServer
		mu.Unlock()
		if gotAuto || gotRetry {
			t.Fatalf("AutoReconnect=%v ConnectRetry=%v, want session-owned retries", gotAuto, gotRetry)
		}

		if gotClean {
			t.Fatal("CleanSession = true, want the SessionConfig value false")
		}
		if gotServer != "wss://realtime.printago.io" {
			t.Fatalf("broker = %q, want wss://realtime.printago.io", gotServer)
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
		s.SetConnectRetryInterval(10 * time.Millisecond)
		broker := newFakeBroker(t, &fakeBrokerConfig{reconnect: true})
		ctx, cancel := context.WithCancel(context.Background())
		errCh := goRun(t, ctx, cancel, s, broker.dial)

		first := waitSubs(t, errCh, broker.subscribed)
		second := waitSubs(t, errCh, broker.subscribed)
		assertTopics(t, first, wantTopics)
		assertTopics(t, second, wantTopics)

		auto, retry, clean, server := broker.options()
		if auto || retry {
			t.Fatalf("AutoReconnect=%v ConnectRetry=%v, want session-owned retries", auto, retry)
		}

		if !clean {
			t.Fatal("CleanSession = false, want the SessionConfig value true")
		}
		if server != "wss://realtime.printago.io" {
			t.Fatalf("broker = %q, want wss://realtime.printago.io", server)
		}
	})

	t.Run("dropped", func(t *testing.T) {
		logs.reset()
		rec := &callRecorder{}
		store := &recordingStore{}
		s := testSession()
		s.SetRefetch(rec.refetch)
		s.SetStore(store)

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
			t.Fatalf("calls = %v, want no invalidate or refetch for drops or an ignored topic", got)
		}
		if got := store.enqueues(); len(got) != 0 {
			t.Fatalf("enqueues = %+v, want none for drops or %s", got, partsTopic)
		}
	})
}

type callRecorder struct {
	mu     sync.Mutex
	events []string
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

type enqueuedMessage struct {
	topic   string
	payload []byte
}

type recordingStore struct {
	mu     sync.Mutex
	ctxs   []context.Context
	subs   []int32
	lost   int
	queued []enqueuedMessage
	broker *fakeBroker
}

func (r *recordingStore) Connected(ctx context.Context) {
	var subs int32
	if r.broker != nil {
		subs = r.broker.subscribePackets.Load()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctxs = append(r.ctxs, ctx)
	r.subs = append(r.subs, subs)
}

func (r *recordingStore) ConnectionLost() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost++
}

func (r *recordingStore) Enqueue(topic string, payload []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queued = append(r.queued, enqueuedMessage{topic: topic, payload: append([]byte(nil), payload...)})
}

func (r *recordingStore) contexts() []context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]context.Context, len(r.ctxs))
	copy(out, r.ctxs)
	return out
}

func (r *recordingStore) subsAtConnect() []int32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]int32, len(r.subs))
	copy(out, r.subs)
	return out
}

func (r *recordingStore) lostCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lost
}

func (r *recordingStore) connectedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ctxs)
}

func (r *recordingStore) enqueues() []enqueuedMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]enqueuedMessage, len(r.queued))
	copy(out, r.queued)
	return out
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

func waitEnqueues(t *testing.T, store *recordingStore, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(store.enqueues()) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("enqueues = %d, want %d (%+v)", len(store.enqueues()), n, store.enqueues())
}

func waitConnected(t *testing.T, errCh <-chan error, store *recordingStore, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before Connected", err)
		default:
		}
		if store.connectedCount() >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Connected count = %d, want %d", store.connectedCount(), n)
}

func waitLost(t *testing.T, errCh <-chan error, store *recordingStore, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("Run returned %v before ConnectionLost", err)
		default:
		}
		if store.lostCount() >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("ConnectionLost count = %d, want %d", store.lostCount(), n)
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
	firstAck  string
	reconnect bool
	pubs      []mqttPub

	mu               sync.Mutex
	auto             bool
	retry            bool
	clean            bool
	server           string
	serverConn       net.Conn
	sawOptions       bool
	subCount         int
	subscribePackets atomic.Int32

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
		if uri != nil {
			b.server = uri.String()
		}
	}
	b.mu.Unlock()
	client, conn := net.Pipe()
	b.mu.Lock()
	b.serverConn = conn
	b.mu.Unlock()
	go b.serve(conn)
	return client, nil
}

func (b *fakeBroker) closeServer() {
	b.mu.Lock()
	conn := b.serverConn
	b.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (b *fakeBroker) publish(pub mqttPub) error {
	b.mu.Lock()
	conn := b.serverConn
	b.mu.Unlock()
	if conn == nil {
		return errors.New("broker has no connection")
	}
	pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	pkt.TopicName = pub.topic
	pkt.Payload = pub.payload
	return pkt.Write(conn)
}

func (b *fakeBroker) options() (auto, retry, clean bool, server string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.auto, b.retry, b.clean, b.server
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
		attempt := b.subscribePackets.Add(1)
		reply := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
		reply.MessageID = sub.MessageID
		reply.ReturnCodes = make([]byte, len(sub.Topics))
		if attempt == 1 {
			switch b.firstAck {
			case "drop":
				return
			case "reject":
				reply.ReturnCodes[2] = 0x80
			case "short":
				reply.ReturnCodes = reply.ReturnCodes[:len(reply.ReturnCodes)-1]
			}
		}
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

func TestFallbackStatExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testSession()
		var calls atomic.Int32
		s.SetPrintProgressNotify(func() { calls.Add(1) })
		s.ClassifyMessage("stores/store-42/printer-stats/p1", []byte(`{"printerId":"p1","state":"IDLE"}`))
		s.ClassifyMessage("stores/store-42/printer-stats/p2", []byte(`{"printerId":"p2","state":"RUNNING","expiresAt":"invalid"}`))
		time.Sleep(59 * time.Second)
		stats := s.PrinterStats()
		if len(stats) != 2 || calls.Load() != 1 {
			t.Fatal("expected both fresh stats and a progress notification")
		}
		time.Sleep(2 * time.Second)
		if len(s.PrinterStats()) != 0 || !stats["p1"].Expired() || !stats["p2"].Expired() || calls.Load() != 2 {
			t.Fatal("expected both stats to expire and notify after one minute")
		}
	})
}

func TestIdleAndExpiryNotify(t *testing.T) {
	s := testSession()
	var calls atomic.Int32
	s.SetPrintProgressNotify(func() { calls.Add(1) })
	topic := "stores/store-42/printer-stats/p1"
	s.ClassifyMessage(topic, []byte(`{"printerId":"p1","state":"IDLE"}`))
	waitForCalls(t, &calls, 1)
	if calls.Load() != 1 {
		t.Fatal("missing idle notification")
	}
	expiry := time.Now().Add(100 * time.Millisecond).Format(time.RFC3339Nano)
	s.ClassifyMessage(topic, []byte(`{"printerId":"p1","state":"IDLE","expiresAt":"`+expiry+`"}`))
	waitForCalls(t, &calls, 2)
	if calls.Load() != 2 {
		t.Fatal("missing expiration notification")
	}
	if _, ok := s.PrinterStats()["p1"]; ok {
		t.Fatal("expired stat visible")
	}
}
