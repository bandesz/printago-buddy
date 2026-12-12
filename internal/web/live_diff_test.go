package web

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDiffQueueNilPreviousSnapshot(t *testing.T) {
	next := &QueueView{
		SnapshotHTML: `<div id="queue-live">first</div>`,
		Rows: []QueueRow{
			{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		},
	}

	got := Diff(nil, next)

	want := []LiveMessage{{
		Type: "snapshot",
		HTML: `<div id="queue-live">first</div>`,
	}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueStructuralChangeSnapshot(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*QueueView)
	}{
		{name: "banner", mutate: func(v *QueueView) { v.Banner = "Failed to load print jobs: down" }},
		{name: "smartQueueOn", mutate: func(v *QueueView) { v.SmartQueueOn = true }},
		{name: "divider", mutate: func(v *QueueView) { v.Divider = true }},
		{name: "emptiness", mutate: func(v *QueueView) { v.TableAbsent = true }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			previous := sampleView()
			next := sampleView()
			next.SnapshotHTML = `<div id="queue-live">next</div>`
			next.Rows = []QueueRow{
				{ID: "b", Section: "low", HTML: `<tr id="job-b">b</tr>`},
			}
			test.mutate(next)

			got := Diff(previous, next)

			want := []LiveMessage{{
				Type: "snapshot",
				HTML: `<div id="queue-live">next</div>`,
			}}
			assertLiveMessages(t, got, want)
		})
	}
}

func TestDiffQueueInsertMiddle(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "c", Section: "normal", HTML: `<tr id="job-c">c</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
		{ID: "c", Section: "normal", HTML: `<tr id="job-c">c</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{{
		Type:    "upsert",
		ID:      "b",
		Section: "normal",
		Before:  "c",
		HTML:    `<tr id="job-b">b</tr>`,
	}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueHTMLChange(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">old</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
		{ID: "c", Section: "low", HTML: `<tr id="job-c">c</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">new</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
		{ID: "c", Section: "low", HTML: `<tr id="job-c">c</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{{
		Type:    "upsert",
		ID:      "a",
		Section: "normal",
		Before:  "b",
		HTML:    `<tr id="job-a">new</tr>`,
	}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueLastNormalRowHTML(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">old</tr>`},
		{ID: "c", Section: "low", HTML: `<tr id="job-c">c</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">new</tr>`},
		{ID: "c", Section: "low", HTML: `<tr id="job-c">c</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{{
		Type:    "upsert",
		ID:      "b",
		Section: "normal",
		Before:  "",
		HTML:    `<tr id="job-b">new</tr>`,
	}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueRemove(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
		{ID: "c", Section: "normal", HTML: `<tr id="job-c">c</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "c", Section: "normal", HTML: `<tr id="job-c">c</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{{Type: "remove", ID: "b"}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueTwoInsertsReverse(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
		{ID: "c", Section: "normal", HTML: `<tr id="job-c">c</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{
		{
			Type:    "upsert",
			ID:      "c",
			Section: "normal",
			Before:  "",
			HTML:    `<tr id="job-c">c</tr>`,
		},
		{
			Type:    "upsert",
			ID:      "b",
			Section: "normal",
			Before:  "c",
			HTML:    `<tr id="job-b">b</tr>`,
		},
	}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueUnchanged(t *testing.T) {
	previous := sampleView()
	next := sampleView()

	got := Diff(previous, next)

	if len(got) != 0 {
		t.Fatalf("Diff() = %#v, want no messages", got)
	}
}

func TestDiffQueueSectionChange(t *testing.T) {
	previous := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "normal", HTML: `<tr id="job-b">b</tr>`},
	}}
	next := &QueueView{Rows: []QueueRow{
		{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
		{ID: "b", Section: "low", HTML: `<tr id="job-b">b</tr>`},
	}}

	got := Diff(previous, next)

	want := []LiveMessage{{
		Type:    "upsert",
		ID:      "b",
		Section: "low",
		Before:  "",
		HTML:    `<tr id="job-b">b</tr>`,
	}}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueReorder(t *testing.T) {
	row := func(id string) QueueRow {
		return QueueRow{ID: id, Section: "normal", HTML: `<tr id="job-` + id + `">` + id + `</tr>`}
	}
	previous := &QueueView{Rows: []QueueRow{row("a"), row("b"), row("c")}}
	next := &QueueView{Rows: []QueueRow{row("c"), row("a"), row("b")}}

	got := Diff(previous, next)

	want := []LiveMessage{
		{Type: "upsert", ID: "b", Section: "normal", Before: "", HTML: `<tr id="job-b">b</tr>`},
		{Type: "upsert", ID: "a", Section: "normal", Before: "b", HTML: `<tr id="job-a">a</tr>`},
		{Type: "upsert", ID: "c", Section: "normal", Before: "a", HTML: `<tr id="job-c">c</tr>`},
	}
	assertLiveMessages(t, got, want)
}

func TestDiffQueueBlockMove(t *testing.T) {
	row := func(id string) QueueRow {
		return QueueRow{ID: id, Section: "normal", HTML: `<tr id="job-` + id + `">` + id + `</tr>`}
	}
	previous := &QueueView{Rows: []QueueRow{row("a"), row("b"), row("c"), row("d")}}
	next := &QueueView{Rows: []QueueRow{row("c"), row("d"), row("a"), row("b")}}

	got := Diff(previous, next)

	want := []LiveMessage{
		{Type: "upsert", ID: "b", Section: "normal", Before: "", HTML: `<tr id="job-b">b</tr>`},
		{Type: "upsert", ID: "a", Section: "normal", Before: "b", HTML: `<tr id="job-a">a</tr>`},
		{Type: "upsert", ID: "d", Section: "normal", Before: "a", HTML: `<tr id="job-d">d</tr>`},
		{Type: "upsert", ID: "c", Section: "normal", Before: "d", HTML: `<tr id="job-c">c</tr>`},
	}
	assertLiveMessages(t, got, want)
	if applied := applyQueueMessages([]string{"a", "b", "c", "d"}, got); !slices.Equal(applied, []string{"c", "d", "a", "b"}) {
		t.Fatalf("applied = %v, want [c d a b]", applied)
	}
}

func TestLiveMessageJSON(t *testing.T) {
	upsert, err := json.Marshal(LiveMessage{
		Type:    "upsert",
		ID:      "job-c",
		Section: "normal",
		Before:  "",
		HTML:    `<tr>c</tr>`,
	})
	if err != nil {
		t.Fatalf("marshal upsert: %v", err)
	}
	if !strings.Contains(string(upsert), `"before":""`) {
		t.Fatalf("upsert JSON = %s, want \"before\":\"\"", upsert)
	}

	remove, err := json.Marshal(LiveMessage{Type: "remove", ID: "job-b"})
	if err != nil {
		t.Fatalf("marshal remove: %v", err)
	}
	removeJSON := string(remove)
	if !strings.Contains(removeJSON, `"type":"remove"`) || !strings.Contains(removeJSON, `"id":"job-b"`) {
		t.Fatalf("remove JSON = %s, want type and id", remove)
	}
	if strings.Contains(removeJSON, "html") {
		t.Fatalf("remove JSON = %s, want no html", remove)
	}

	snapshot, err := json.Marshal(LiveMessage{Type: "snapshot", HTML: `<div>snap</div>`})
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	snapshotJSON := string(snapshot)
	if !strings.Contains(snapshotJSON, `"type":"snapshot"`) || !strings.Contains(snapshotJSON, `"html"`) {
		t.Fatalf("snapshot JSON = %s, want type and html", snapshot)
	}
	if strings.Contains(snapshotJSON, `"id"`) || strings.Contains(snapshotJSON, `"before"`) {
		t.Fatalf("snapshot JSON = %s, want no id or before", snapshot)
	}
}

func TestLiveMessageNextPrinter(t *testing.T) {
	empty, err := json.Marshal(LiveMessage{Type: "next-printer", Text: ""})
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	if string(empty) != `{"type":"next-printer","text":""}` {
		t.Fatalf("empty JSON = %s, want %s", empty, `{"type":"next-printer","text":""}`)
	}

	busy, err := json.Marshal(LiveMessage{Type: "next-printer", Text: "next printer available in\n4 minutes"})
	if err != nil {
		t.Fatalf("marshal busy: %v", err)
	}
	if string(busy) != `{"type":"next-printer","text":"next printer available in\n4 minutes"}` {
		t.Fatalf("busy JSON = %s, want the badge text", busy)
	}
}

func TestLiveMessageDataStatus(t *testing.T) {
	empty, err := json.Marshal(LiveMessage{Type: "data-status", Text: ""})
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	if string(empty) != `{"type":"data-status","text":""}` {
		t.Fatalf("empty JSON = %s, want %s", empty, `{"type":"data-status","text":""}`)
	}

	stale, err := json.Marshal(LiveMessage{Type: "data-status", Text: "Data is stale"})
	if err != nil {
		t.Fatalf("marshal stale: %v", err)
	}
	if string(stale) != `{"type":"data-status","text":"Data is stale"}` {
		t.Fatalf("stale JSON = %s, want %s", stale, `{"type":"data-status","text":"Data is stale"}`)
	}
}

func sampleView() *QueueView {
	return &QueueView{
		Banner:       "",
		SmartQueueOn: false,
		Divider:      false,
		TableAbsent:  false,
		SnapshotHTML: `<div id="queue-live">same</div>`,
		Rows: []QueueRow{
			{ID: "a", Section: "normal", HTML: `<tr id="job-a">a</tr>`},
			{ID: "c", Section: "low", HTML: `<tr id="job-c">c</tr>`},
		},
	}
}

// applyQueueMessages moves existing ids the way a client applies upserts:
// each upsert inserts that id before Before, or at the end of the list when Before is "".
func applyQueueMessages(order []string, msgs []LiveMessage) []string {
	ids := append([]string(nil), order...)
	for _, msg := range msgs {
		if msg.Type != "upsert" {
			continue
		}
		ids = removeID(ids, msg.ID)
		at := len(ids)
		if msg.Before != "" {
			for i, id := range ids {
				if id == msg.Before {
					at = i
					break
				}
			}
		}
		ids = append(ids[:at], append([]string{msg.ID}, ids[at:]...)...)
	}
	return ids
}

func removeID(ids []string, id string) []string {
	for i, existing := range ids {
		if existing == id {
			return append(ids[:i], ids[i+1:]...)
		}
	}
	return ids
}

func assertLiveMessages(t *testing.T, got, want []LiveMessage) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d\ngot  %#v\nwant %#v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("message %d = %#v, want %#v", i, got[i], want[i])
		}
	}
}
