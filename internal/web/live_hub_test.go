package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestLivePageQuery(t *testing.T) {
	fx := newLiveFixture(t, &viewClient{}, nil)

	t.Run("unknown page", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, fx.srv.URL+"/live?page=other", nil)
		if err == nil {
			conn.Close(websocket.StatusNormalClosure, "")
			t.Fatal("page=other upgraded")
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			t.Fatal("upgraded")
		}
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.TrimSpace(string(body)) != "unknown page" {
			t.Fatalf("body = %q, want unknown page", body)
		}
	})

	t.Run("queue", func(t *testing.T) {
		queue := newLiveFixture(t, &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}, nil)
		_, frames := queue.dial(t)
		msg := awaitLive(t, frames)
		assertSnapshotContains(t, msg, `id="queue-live"`, `id="job-job-a"`)
	})

	t.Run("plain get", func(t *testing.T) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fx.srv.URL+"/live?page=queue", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusSwitchingProtocols || resp.Header.Get("Upgrade") != "" {
			t.Fatal("plain GET upgraded")
		}
	})
}

func TestPrintersLiveSnapshot(t *testing.T) {
	t.Run("opening", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", false)}}, nil)
		frames := dialLivePageRaw(t, fx, "printers")

		got := awaitRawFrames(t, frames)
		assertOpeningStatus(t, got, `{"type":"data-status","text":""}`)
		var msg LiveMessage
		if err := json.Unmarshal([]byte(got[0]), &msg); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg.HTML, `id="printers-live"`) {
			t.Fatalf("snapshot = %s, want id=printers-live", msg.HTML)
		}
	})

	t.Run("reconnect", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", false)}}
		fx := newLiveFixture(t, api, nil)
		conn, frames := fx.dialPage(t, "printers")
		opening := awaitLive(t, frames)
		if !strings.Contains(opening.HTML, "Alpha") {
			t.Fatalf("snapshot = %s, want Alpha", opening.HTML)
		}

		api.printers = []printago.Printer{livePrinter("alpha", "Zulu", false)}
		fx.hub.Refresh(context.Background())
		awaitFrames(t, frames)
		conn.Close(websocket.StatusNormalClosure, "")

		_, again := fx.dialPage(t, "printers")
		snap := awaitLive(t, again)
		if !strings.Contains(snap.HTML, `id="printers-live"`) || !strings.Contains(snap.HTML, "Zulu") {
			t.Fatalf("reconnect snapshot = %s, want the current printers view", snap.HTML)
		}
	})

	t.Run("ready post", func(t *testing.T) {
		api := newReadyToggleClient(t)
		fx := newLiveFixture(t, api, nil)
		_, queueFrames := fx.dialPage(t, "queue")
		awaitLive(t, queueFrames)
		_, printerFrames := fx.dialPage(t, "printers")
		opening := awaitLive(t, printerFrames)
		assertReadyToggle(t, opening.HTML, readyToggleID, false)

		postPrinterReadyOK(t, fx)
		got := awaitFrames(t, printerFrames)
		if len(got) != 1 || got[0].Type != "upsert" || got[0].ID != readyToggleID {
			t.Fatalf("frames = %#v, want one upsert for %s", got, readyToggleID)
		}
		if !strings.Contains(got[0].HTML, `id="printer-`+readyToggleID+`"`) {
			t.Fatalf("upsert = %s, want the printer article", got[0].HTML)
		}
		assertReadyToggle(t, got[0].HTML, readyToggleID, true)
		expectQuiet(t, queueFrames)
	})
}

func TestReadyRefresh(t *testing.T) {
	t.Run("older read does not replace posted ready", func(t *testing.T) {
		api := newReadyToggleClient(t)
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", "https://cdn.example/pending.png", "")}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		opening := awaitLive(t, frames)
		assertReadyToggle(t, opening.HTML, readyToggleID, false)
		api.mu.Lock()
		for i := range api.printers {
			if api.printers[i].ID == readyToggleID {
				api.printers[i].Tags = []string{"buddy"}
			}
		}
		api.mu.Unlock()

		release := make(chan struct{})
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
		entered := make(chan struct{})
		var blockNext atomic.Bool
		blockNext.Store(true)
		api.setActiveHook(func(context.Context) {
			if !blockNext.CompareAndSwap(true, false) {
				return
			}
			close(entered)
			<-release
		})

		olderDone := make(chan struct{})
		go func() {
			fx.hub.Refresh(context.Background())
			close(olderDone)
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not reach active jobs")
		}

		postPrinterReadyOK(t, fx)
		got := awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "upsert" || got[0].ID != readyToggleID {
			t.Fatalf("frames = %#v, want one upsert for %s", got, readyToggleID)
		}
		assertReadyToggle(t, got[0].HTML, readyToggleID, true)
		if strings.Contains(got[0].HTML, "Failed to match print jobs") {
			t.Fatalf("ready refresh published an aborted match:\n%s", got[0].HTML)
		}
		assertNoGroupMatching(t, api)

		releaseOnce.Do(func() { close(release) })
		select {
		case <-olderDone:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not finish")
		}
		expectQuiet(t, frames)
		fx.hub.mu.Lock()
		html := ""
		if fx.hub.printers != nil {
			html = fx.hub.printers.HTML
		}
		fx.hub.mu.Unlock()
		assertReadyToggle(t, html, readyToggleID, true)

		api.setActiveHook(nil)
		api.printersErr = errors.New("disk full")
		kept := fx.hub.server.BuildPrintersView(context.Background())
		if !strings.Contains(kept.HTML, "Failed to load printers: disk full") {
			t.Fatalf("kept view = %s, want the printer-load banner", kept.HTML)
		}
		assertReadyToggle(t, articleByID(t, kept.HTML, "printer-"+readyToggleID), readyToggleID, true)
	})

	t.Run("canceled build is not kept", func(t *testing.T) {
		api := newReadyToggleClient(t)
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		opening := awaitLive(t, frames)
		if !strings.Contains(opening.HTML, "Idle") {
			t.Fatalf("opening = %s, want Idle", opening.HTML)
		}

		api.mu.Lock()
		for i := range api.printers {
			if api.printers[i].ID == readyToggleID {
				api.printers[i].Name = "Renamed"
				api.printers[i].ConfirmedReady = true
			}
		}
		api.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		api.setActiveHook(func(context.Context) { cancel() })
		fx.hub.Refresh(ctx)
		expectQuiet(t, frames)
		fx.hub.mu.Lock()
		html := ""
		if fx.hub.printers != nil {
			html = fx.hub.printers.HTML
		}
		fx.hub.mu.Unlock()
		if !strings.Contains(html, "Idle") || strings.Contains(html, "Renamed") {
			t.Fatalf("hub printers = %s, want the view from before the canceled build", html)
		}

		api.setActiveHook(nil)
		api.printersErr = errors.New("disk full")
		kept := fx.hub.server.BuildPrintersView(context.Background())
		if !strings.Contains(kept.HTML, "Failed to load printers: disk full") {
			t.Fatalf("kept view = %s, want the printer-load banner", kept.HTML)
		}
		if !strings.Contains(kept.HTML, "Idle") || strings.Contains(kept.HTML, "Renamed") || !strings.Contains(kept.HTML, `id="printer-`+readyToggleID+`"`) {
			t.Fatalf("canceled build became the kept articles:\n%s", kept.HTML)
		}
	})

	t.Run("ready post finishes matching after cancel", func(t *testing.T) {
		api := newReadyToggleClient(t)
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", "https://cdn.example/pending.png", "")}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		opening := awaitLive(t, frames)
		assertReadyToggle(t, opening.HTML, readyToggleID, false)

		api.mu.Lock()
		for i := range api.printers {
			if api.printers[i].ID == readyToggleID {
				api.printers[i].ConfirmedReady = true
				api.printers[i].Tags = []string{"buddy"}
			}
		}
		api.mu.Unlock()
		gen := fx.hub.server.readyGen.Add(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ctx = context.WithValue(ctx, readyConfirmKey{}, gen)
		api.setActiveHook(func(context.Context) { cancel() })

		fx.hub.Refresh(ctx)
		got := awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "upsert" || got[0].ID != readyToggleID {
			t.Fatalf("frames = %#v, want the posted checkbox", got)
		}
		if strings.Contains(got[0].HTML, "Failed to match print jobs") {
			t.Fatalf("ready refresh published an aborted match:\n%s", got[0].HTML)
		}
		assertReadyToggle(t, got[0].HTML, readyToggleID, true)

		api.setActiveHook(nil)
		api.printersErr = errors.New("disk full")
		kept := fx.hub.server.BuildPrintersView(context.Background())
		if !strings.Contains(kept.HTML, "Failed to load printers: disk full") || !strings.Contains(kept.HTML, `class="ready-on"`) {
			t.Fatalf("canceled ready refresh was not the kept articles:\n%s", kept.HTML)
		}
		assertReadyToggle(t, articleByID(t, kept.HTML, "printer-"+readyToggleID), readyToggleID, true)
	})
}

func TestPrintersLiveUpsertAndRemove(t *testing.T) {
	t.Run("next and last", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{
			livePrinter("charlie", "Charlie", false),
			livePrinter("alpha", "Alpha", false),
		}}
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetPrinterStats(idleStats("alpha"))
		frames := dialLivePageRaw(t, fx, "printers")
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		api.printers = []printago.Printer{
			livePrinter("alpha", "Alpha", true),
			livePrinter("charlie", "Charlie", false),
		}
		fx.hub.Refresh(context.Background())
		lines := awaitRawFrames(t, frames)
		msgs := decodeLive(t, lines)
		text, saw, rest := splitBadge(t, msgs)
		if !saw || text != "next printer available in\n0 minutes" || len(rest) != 1 || rest[0].Type != "upsert" || rest[0].ID != "alpha" || rest[0].Before != "charlie" {
			t.Fatalf("frames = %#v, want an alpha upsert before charlie and the badge", msgs)
		}
		if !strings.Contains(lines[0], `"before":"charlie"`) || !strings.Contains(msgs[0].HTML, `id="printer-alpha"`) {
			t.Fatalf("frame = %s, want before charlie and the alpha article", lines[0])
		}

		api.printers = []printago.Printer{
			livePrinter("alpha", "Alpha", true),
			livePrinter("charlie", "Charlie", true),
		}
		fx.hub.Refresh(context.Background())
		lines = awaitRawFrames(t, frames)
		msgs = decodeLive(t, lines)
		if _, saw, rest := splitBadge(t, msgs); saw || len(rest) != 1 || rest[0].Type != "upsert" || rest[0].ID != "charlie" || rest[0].Before != "" {
			t.Fatalf("frames = %#v, want a charlie upsert last", msgs)
		}
		if !strings.Contains(lines[0], `"before":""`) || !strings.Contains(msgs[0].HTML, `id="printer-charlie"`) {
			t.Fatalf("frame = %s, want before empty and the charlie article", lines[0])
		}
	})

	t.Run("remove", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{
			livePrinter("alpha", "Alpha", false),
			livePrinter("charlie", "Charlie", false),
		}}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		awaitLive(t, frames)

		api.printers = []printago.Printer{livePrinter("charlie", "Charlie", false)}
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, frames)
		removed, ok := liveFrame(got, "remove", "alpha")
		if !ok || removed.ID != "alpha" {
			t.Fatalf("frames = %#v, want remove alpha", got)
		}
		for _, msg := range got {
			if msg.Type == "snapshot" || msg.Type == "upsert" {
				t.Fatalf("frames = %#v, want remove without snapshot or upsert", got)
			}
		}
	})

	t.Run("insert order", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{
			livePrinter("alpha", "Alpha", false),
			livePrinter("charlie", "Charlie", false),
		}}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		awaitLive(t, frames)

		api.printers = []printago.Printer{
			livePrinter("alpha", "Alpha", false),
			livePrinter("bravo", "Bravo", false),
			livePrinter("charlie", "Charlie", false),
		}
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, frames)
		if len(got) != 2 ||
			got[0].Type != "upsert" || got[0].ID != "bravo" || got[0].Before != "charlie" ||
			got[1].Type != "upsert" || got[1].ID != "alpha" || got[1].Before != "bravo" {
			t.Fatalf("frames = %#v, want bravo then alpha", got)
		}
		if !strings.Contains(got[0].HTML, `id="printer-bravo"`) || !strings.Contains(got[1].HTML, `id="printer-alpha"`) {
			t.Fatalf("frames = %#v, want printer articles", got)
		}
	})

	t.Run("banner", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{
			livePrinter("alpha", "Alpha", false),
			livePrinter("charlie", "Charlie", false),
		}}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		awaitLive(t, frames)

		api.slotsErr = errors.New("disk full")
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "snapshot" {
			t.Fatalf("frames = %#v, want one snapshot", got)
		}
		html := got[0].HTML
		if !strings.Contains(html, "Failed to load printer slots: disk full") ||
			!strings.Contains(html, `id="printer-alpha"`) ||
			!strings.Contains(html, `id="printer-charlie"`) {
			t.Fatalf("snapshot = %s", html)
		}
		for _, msg := range got {
			if msg.Type == "upsert" || msg.Type == "remove" {
				t.Fatalf("frames = %#v, want no upsert or remove", got)
			}
		}
	})

	t.Run("grid", func(t *testing.T) {
		api := &viewClient{}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")
		opening := awaitLive(t, frames)
		if !strings.Contains(opening.HTML, `id="printers-empty"`) {
			t.Fatalf("snapshot = %s, want an empty grid", opening.HTML)
		}

		api.printers = []printago.Printer{livePrinter("alpha", "Alpha", false)}
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "snapshot" || !strings.Contains(got[0].HTML, `id="printer-alpha"`) {
			t.Fatalf("frames = %#v, want one snapshot when the grid appears", got)
		}
		for _, msg := range got {
			if msg.Type == "upsert" || msg.Type == "remove" {
				t.Fatalf("frames = %#v, want no upsert or remove", got)
			}
		}

		api.printers = nil
		fx.hub.Refresh(context.Background())
		got = awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "snapshot" || !strings.Contains(got[0].HTML, `id="printers-empty"`) {
			t.Fatalf("frames = %#v, want one snapshot when the grid disappears", got)
		}
		for _, msg := range got {
			if msg.Type == "upsert" || msg.Type == "remove" {
				t.Fatalf("frames = %#v, want no upsert or remove", got)
			}
		}
	})

	t.Run("other page", func(t *testing.T) {
		api := &viewClient{
			jobs:     []printago.PrintJob{liveJob("job-a", "Alpha job")},
			printers: []printago.Printer{livePrinter("alpha", "Alpha", false)},
		}
		fx := newLiveFixture(t, api, nil)
		_, queueFrames := fx.dialPage(t, "queue")
		awaitLive(t, queueFrames)
		_, printerFrames := fx.dialPage(t, "printers")
		awaitLive(t, printerFrames)

		api.printers = []printago.Printer{livePrinter("alpha", "Alpha", false)}
		api.printers[0].ConfirmedReady = true
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, printerFrames)
		upsert, ok := liveFrame(got, "upsert", "alpha")
		if !ok || !strings.Contains(upsert.HTML, `id="printer-alpha"`) || strings.Contains(upsert.HTML, `id="job-`) {
			t.Fatalf("frames = %#v, want a printer upsert", got)
		}
		for _, msg := range got {
			if msg.Type == "snapshot" || strings.Contains(msg.HTML, `id="job-`) {
				t.Fatalf("frames = %#v, want no queue upsert", got)
			}
		}
		expectQuiet(t, queueFrames)

		api.jobs = append(api.jobs, liveJob("job-b", "Beta job"))
		fx.hub.Refresh(context.Background())
		queueGot := awaitFrames(t, queueFrames)
		job, ok := liveFrame(queueGot, "upsert", "job-b")
		if !ok || !strings.Contains(job.HTML, `id="job-job-b"`) {
			t.Fatalf("frames = %#v, want a queue upsert for job-b", queueGot)
		}
		for _, msg := range queueGot {
			if strings.Contains(msg.HTML, `id="printer-`) {
				t.Fatalf("frames = %#v, want no printer frame", queueGot)
			}
		}
		expectQuiet(t, printerFrames)
	})
}

func TestLiveNextPrinter(t *testing.T) {
	jobID := "job-1"
	printerID := "p1"
	minutes := 10.0
	api := &viewClient{
		printers: []printago.Printer{{
			ID: printerID, Name: "Alpha", IsOnline: true, PrintingJobID: &jobID,
		}},
		activeJobs: []printago.PrintJob{{
			ID: jobID, Status: "printing", AssignedPrinterID: &printerID,
		}},
	}
	fx := newLiveFixture(t, api, nil)
	fx.hub.server.SetPrinterStats(func() map[string]realtime.PrinterStat {
		return map[string]realtime.PrinterStat{
			printerID: {PrintJobID: jobID, PrintMinutesLeft: &minutes, State: "RUNNING"},
		}
	})
	printerFrames := dialLivePageRaw(t, fx, "printers")
	queueFrames := dialLivePageRaw(t, fx, "queue")
	for _, frames := range []<-chan string{printerFrames, queueFrames} {
		opening := awaitRawFrames(t, frames)
		if len(opening) == 0 || !strings.Contains(opening[0], `"nextPrinter":"next printer available in\n10 minutes"`) {
			t.Fatal("missing opening availability")
		}
	}

	minutes = 4
	fx.hub.Refresh(context.Background())
	want := `{"type":"next-printer","text":"next printer available in\n4 minutes"}`
	if !rawFrameHas(awaitRawFrames(t, printerFrames), want) {
		t.Fatal("printers socket missing", want)
	}
	got := awaitRawFrames(t, queueFrames)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("queue frames = %q, want only the badge", got)
	}

	fx.hub.Refresh(context.Background())
	expectRawQuiet(t, printerFrames)
	expectRawQuiet(t, queueFrames)

	api.mu.Lock()
	api.printers[0].IsOnline = false
	api.mu.Unlock()
	fx.hub.Refresh(context.Background())
	cleared := `{"type":"next-printer","text":""}`
	if !rawFrameHas(awaitRawFrames(t, printerFrames), cleared) {
		t.Fatal("printers socket did not clear the badge")
	}
	got = awaitRawFrames(t, queueFrames)
	if len(got) != 1 || got[0] != cleared {
		t.Fatalf("queue frames = %q, want the badge cleared", got)
	}
}

func splitBadge(t *testing.T, msgs []LiveMessage) (string, bool, []LiveMessage) {
	t.Helper()
	var rest []LiveMessage
	var text string
	var saw bool
	for _, msg := range msgs {
		if msg.Type != "next-printer" {
			rest = append(rest, msg)
			continue
		}
		if saw {
			t.Fatalf("frames = %#v, want one badge", msgs)
		}
		saw = true
		text = msg.Text
	}
	return text, saw, rest
}

func snapshotAndBadge(t *testing.T, frames []LiveMessage) (LiveMessage, string, bool) {
	t.Helper()
	text, saw, rest := splitBadge(t, frames)
	if len(rest) != 1 || rest[0].Type != "snapshot" {
		t.Fatalf("frames = %#v, want one snapshot", frames)
	}
	return rest[0], text, saw
}

func rawFrameHas(frames []string, want string) bool {
	for _, frame := range frames {
		if frame == want {
			return true
		}
	}
	return false
}

func TestPrintersLiveDataStatus(t *testing.T) {
	t.Run("opening", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", false)}}, nil)
		fx.hub.server.SetDataStatus(func() string { return "Data is stale" })
		frames := dialLivePageRaw(t, fx, "printers")

		got := awaitRawFrames(t, frames)
		assertOpeningStatus(t, got, `{"type":"data-status","text":"Data is stale"}`)
		var msg LiveMessage
		if err := json.Unmarshal([]byte(got[0]), &msg); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg.HTML, `id="printers-live"`) {
			t.Fatalf("snapshot = %s, want id=printers-live", msg.HTML)
		}
	})

	t.Run("text change", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", false)}}
		fx := newLiveFixture(t, api, nil)
		text := ""
		fx.hub.server.SetDataStatus(func() string { return text })
		frames := dialLivePageRaw(t, fx, "printers")
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		text = "Data is stale"
		fx.hub.Refresh(context.Background())
		got := awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":"Data is stale"}` {
			t.Fatalf("frames = %q, want one stale data-status", got)
		}

		fx.hub.Refresh(context.Background())
		expectRawQuiet(t, frames)

		text = ""
		fx.hub.Refresh(context.Background())
		got = awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":""}` {
			t.Fatalf("frames = %q, want one empty data-status", got)
		}
	})

	t.Run("article and text", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", false)}}
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetPrinterStats(idleStats("alpha"))
		text := ""
		fx.hub.server.SetDataStatus(func() string { return text })
		_, frames := fx.dialPage(t, "printers")
		awaitLive(t, frames)

		text = "Data is stale"
		api.printers = []printago.Printer{livePrinter("alpha", "Alpha", true)}
		fx.hub.Refresh(context.Background())
		got := awaitFrames(t, frames)
		var status, upsert, badge int
		for _, msg := range got {
			switch msg.Type {
			case "data-status":
				status++
				if msg.Text != "Data is stale" {
					t.Fatalf("data-status = %+v", msg)
				}
			case "upsert":
				if msg.ID != "alpha" || !strings.Contains(msg.HTML, `id="printer-alpha"`) {
					t.Fatalf("upsert = %+v, want alpha", msg)
				}
				upsert++
			case "next-printer":
				badge++
				if msg.Text != "next printer available in\n0 minutes" {
					t.Fatalf("next-printer = %+v", msg)
				}
			default:
				t.Fatalf("frame type %q in %#v, want the article, one data-status, and the badge", msg.Type, got)
			}
		}
		if status != 1 || upsert != 1 || badge != 1 {
			t.Fatalf("frames = %#v, want one upsert, one data-status, and the badge", got)
		}
	})

	t.Run("active clock", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", true)}}
		cs := newCountedStore(t, api)
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetDataStatus(cs.store.DataStatusText)
		frames := dialLivePageRaw(t, fx, "printers")

		got := awaitRawFrames(t, frames)
		assertOpeningStatus(t, got, `{"type":"data-status","text":""}`)
		var snap LiveMessage
		if err := json.Unmarshal([]byte(got[0]), &snap); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(snap.HTML, `id="printer-alpha"`) {
			t.Fatalf("snapshot = %s, want the printer article", snap.HTML)
		}

		cs.ageActiveClock(t)
		fx.hub.Refresh(context.Background())
		expectRawQuiet(t, frames)
	})

	t.Run("broker down", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{livePrinter("alpha", "Alpha", true)}}
		cs := newCountedStore(t, api)
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetDataStatus(cs.store.DataStatusText)
		frames := dialLivePageRaw(t, fx, "printers")
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		cs.brokerDownPastMinute(t)
		fx.hub.Refresh(context.Background())
		got := awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":"Data is stale"}` {
			t.Fatalf("frames = %q, want one stale data-status", got)
		}

		second := dialLivePageRaw(t, fx, "printers")
		assertOpeningStatus(t, awaitRawFrames(t, second), `{"type":"data-status","text":"Data is stale"}`)
	})
}

// partialRefreshClient blocks one active-job read inside BuildPrintersView and,
// after armPrinters, the second GetPrinters of a later refresh. The queue view's
// GetPrinters is the first of those two, so the wait falls in BuildPrintersView.
type partialRefreshClient struct {
	*viewClient
	gateMu sync.Mutex

	activeArmed   bool
	activeHeld    bool
	activeEntered chan struct{}
	release       chan struct{}

	printersArmed   bool
	printersN       int
	printersEntered chan struct{}
}

func (c *partialRefreshClient) armActive() {
	c.gateMu.Lock()
	c.activeArmed = true
	c.gateMu.Unlock()
}

func (c *partialRefreshClient) armPrinters() {
	c.gateMu.Lock()
	c.printersArmed = true
	c.gateMu.Unlock()
}

func (c *partialRefreshClient) disarmPrinters() {
	c.gateMu.Lock()
	c.printersArmed = false
	c.gateMu.Unlock()
}

func (c *partialRefreshClient) GetActivePrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.gateMu.Lock()
	block := c.activeArmed && !c.activeHeld
	if block {
		c.activeHeld = true
	}
	c.gateMu.Unlock()
	if block {
		close(c.activeEntered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
		}
	}
	return c.viewClient.GetActivePrintJobs(ctx)
}

func (c *partialRefreshClient) GetPrinters(ctx context.Context) ([]printago.Printer, error) {
	c.gateMu.Lock()
	block := false
	if c.printersArmed {
		c.printersN++
		block = c.printersN == 2
	}
	c.gateMu.Unlock()
	if block {
		close(c.printersEntered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.viewClient.GetPrinters(ctx)
}

func newPartialRefreshClient(printers []printago.Printer, jobs []printago.PrintJob) *partialRefreshClient {
	return &partialRefreshClient{
		viewClient:      &viewClient{printers: printers, jobs: jobs},
		activeEntered:   make(chan struct{}),
		release:         make(chan struct{}),
		printersEntered: make(chan struct{}),
	}
}

func releasePartial(c *partialRefreshClient) func() {
	var once sync.Once
	return func() { once.Do(func() { close(c.release) }) }
}

func TestPrintersLivePartialRefresh(t *testing.T) {
	t.Run("queue-only cancel keeps older printers", func(t *testing.T) {
		gate := newPartialRefreshClient(
			[]printago.Printer{livePrinter("alpha", "Alpha", false)},
			[]printago.PrintJob{liveJob("job-old", "Old job")},
		)
		release := releasePartial(gate)
		t.Cleanup(release)
		srv := newSwitchServer(t, gate, &stubScheduler{})
		hub := NewHub(srv)
		runCtx, runCancel := context.WithCancel(context.Background())
		t.Cleanup(runCancel)
		go hub.Start(runCtx)
		ts := newLiveHTTP(t, srv)

		gate.armActive()
		olderDone := make(chan struct{})
		go func() {
			hub.Refresh(context.Background())
			close(olderDone)
		}()
		select {
		case <-gate.activeEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not reach BuildPrintersView")
		}

		gate.mu.Lock()
		gate.jobs = []printago.PrintJob{liveJob("job-new", "New job")}
		gate.mu.Unlock()

		gate.armPrinters()
		newerCtx, newerCancel := context.WithCancel(context.Background())
		defer newerCancel()
		newerDone := make(chan struct{})
		go func() {
			hub.Refresh(newerCtx)
			close(newerDone)
		}()
		select {
		case <-gate.printersEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("newer refresh did not reach BuildPrintersView")
		}
		newerCancel()
		select {
		case <-newerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("newer refresh did not finish after cancel")
		}

		hub.mu.Lock()
		if hub.printers != nil {
			hub.mu.Unlock()
			t.Fatal("queue-only refresh stored a printers view")
		}
		queueHTML := ""
		if hub.view != nil {
			queueHTML = hub.view.SnapshotHTML
		}
		// Opening would refresh while no printers view has succeeded and would
		// commit one before the snapshot. Keep this nil view so the dial reads it.
		hub.printersSucceeded = true
		hub.mu.Unlock()
		gate.disarmPrinters()
		if !strings.Contains(queueHTML, `id="job-job-new"`) {
			t.Fatalf("queue view = %s, want the newer refresh's job", queueHTML)
		}

		dialCtx, dialCancel := context.WithCancel(context.Background())
		t.Cleanup(dialCancel)
		conn, resp, err := websocket.Dial(dialCtx, ts.URL+"/live?page=printers", nil)
		if err != nil {
			body := ""
			if resp != nil && resp.Body != nil {
				b, _ := io.ReadAll(resp.Body)
				body = string(b)
				resp.Body.Close()
			}
			t.Fatalf("dial: %v body %s", err, body)
		}
		t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
		frames := collectLive(t, conn)
		opening := awaitLive(t, frames)
		if opening.Type != "snapshot" || opening.HTML != "" {
			t.Fatalf("opening snapshot = %+v, want an empty snapshot", opening)
		}
		if !hub.mu.TryLock() {
			t.Fatal("Hub.mu stayed locked after opening printers")
		}
		hub.mu.Unlock()

		release()
		select {
		case <-olderDone:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not finish")
		}
		got := awaitFrames(t, frames)
		if len(got) != 1 || got[0].Type != "snapshot" || !strings.Contains(got[0].HTML, `id="printer-alpha"`) {
			t.Fatalf("frames = %#v, want the older printers snapshot", got)
		}
		hub.mu.Lock()
		printersHTML := ""
		if hub.printers != nil {
			printersHTML = hub.printers.HTML
		}
		queueHTML = ""
		if hub.view != nil {
			queueHTML = hub.view.SnapshotHTML
		}
		hub.mu.Unlock()
		if !strings.Contains(printersHTML, `id="printer-alpha"`) {
			t.Fatalf("stored printers view = %s, want the older refresh", printersHTML)
		}
		if !strings.Contains(queueHTML, `id="job-job-new"`) || strings.Contains(queueHTML, `id="job-job-old"`) {
			t.Fatalf("queue view = %s, want the newer job kept", queueHTML)
		}
	})

	t.Run("newer printers view wins", func(t *testing.T) {
		gate := newPartialRefreshClient(
			[]printago.Printer{livePrinter("alpha", "Alpha", false)},
			nil,
		)
		release := releasePartial(gate)
		t.Cleanup(release)
		srv := newSwitchServer(t, gate, &stubScheduler{})
		hub := NewHub(srv)
		runCtx, runCancel := context.WithCancel(context.Background())
		t.Cleanup(runCancel)
		go hub.Start(runCtx)
		ts := newLiveHTTP(t, srv)

		dialCtx, dialCancel := context.WithCancel(context.Background())
		t.Cleanup(dialCancel)
		conn, resp, err := websocket.Dial(dialCtx, ts.URL+"/live?page=printers", nil)
		if err != nil {
			body := ""
			if resp != nil && resp.Body != nil {
				b, _ := io.ReadAll(resp.Body)
				body = string(b)
				resp.Body.Close()
			}
			t.Fatalf("dial: %v body %s", err, body)
		}
		t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
		frames := collectLive(t, conn)
		awaitLive(t, frames)

		gate.mu.Lock()
		gate.printers = []printago.Printer{livePrinter("alpha", "Older", false)}
		gate.mu.Unlock()
		gate.armActive()

		olderDone := make(chan struct{})
		go func() {
			hub.Refresh(context.Background())
			close(olderDone)
		}()
		select {
		case <-gate.activeEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not reach BuildPrintersView")
		}

		gate.mu.Lock()
		gate.printers = []printago.Printer{livePrinter("alpha", "Newer", false)}
		gate.mu.Unlock()
		newerDone := make(chan struct{})
		go func() {
			hub.Refresh(context.Background())
			close(newerDone)
		}()
		select {
		case <-newerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("newer refresh did not finish")
		}
		got := awaitFrames(t, frames)
		var sawNewer, sawOlder bool
		for _, msg := range got {
			if strings.Contains(msg.HTML, "Newer") {
				sawNewer = true
			}
			if strings.Contains(msg.HTML, "Older") {
				sawOlder = true
			}
		}
		if !sawNewer || sawOlder {
			t.Fatalf("frames = %#v, want the newer printers result", got)
		}

		release()
		select {
		case <-olderDone:
		case <-time.After(2 * time.Second):
			t.Fatal("older refresh did not finish")
		}
		expectQuiet(t, frames)
		hub.mu.Lock()
		html := ""
		if hub.printers != nil {
			html = hub.printers.HTML
		}
		hub.mu.Unlock()
		if !strings.Contains(html, "Newer") || strings.Contains(html, "Older") {
			t.Fatalf("stored printers view = %s, want the newer name", html)
		}
	})
}

func postPrinterReadyOK(t *testing.T, fx *liveFixture) {
	t.Helper()
	form := url.Values{"id": {readyToggleID}, "ready": {"on"}}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, fx.srv.URL+"/printers/ready", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Buddy-Inline", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 body %s", resp.StatusCode, body)
	}
}

func decodeLive(t *testing.T, lines []string) []LiveMessage {
	t.Helper()
	msgs := make([]LiveMessage, 0, len(lines))
	for _, line := range lines {
		var msg LiveMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("frame %s: %v", line, err)
		}
		msgs = append(msgs, msg)
	}
	return msgs
}

func TestLiveHubDataStatus(t *testing.T) {
	t.Run("opening empty", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{}, nil)
		frames := dialLiveRaw(t, fx)

		got := awaitRawFrames(t, frames)
		assertOpeningStatus(t, got, `{"type":"data-status","text":""}`)
	})

	t.Run("opening stale", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{}, nil)
		fx.hub.server.SetDataStatus(func() string { return "Data is stale" })
		frames := dialLiveRaw(t, fx)

		got := awaitRawFrames(t, frames)
		assertOpeningStatus(t, got, `{"type":"data-status","text":"Data is stale"}`)
	})

	t.Run("text change", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}, nil)
		text := ""
		fx.hub.server.SetDataStatus(func() string { return text })
		frames := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		text = "Data is stale"
		fx.hub.Refresh(context.Background())
		got := awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":"Data is stale"}` {
			t.Fatalf("frames = %q, want one stale data-status", got)
		}

		fx.hub.Refresh(context.Background())
		expectRawQuiet(t, frames)

		text = ""
		fx.hub.Refresh(context.Background())
		got = awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":""}` {
			t.Fatalf("frames = %q, want one empty data-status", got)
		}
	})

	t.Run("row and text", func(t *testing.T) {
		api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}
		fx := newLiveFixture(t, api, nil)
		text := ""
		fx.hub.server.SetDataStatus(func() string { return text })
		frames := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		text = "Data is stale"
		api.jobs = append(api.jobs, liveJob("job-b", "Beta"))
		fx.hub.Refresh(context.Background())

		got := awaitRawFrames(t, frames)
		var status int
		var upsert int
		for _, raw := range got {
			var msg LiveMessage
			if err := json.Unmarshal([]byte(raw), &msg); err != nil {
				t.Fatalf("frame %s: %v", raw, err)
			}
			switch msg.Type {
			case "data-status":
				status++
				if raw != `{"type":"data-status","text":"Data is stale"}` {
					t.Fatalf("data-status = %s", raw)
				}
			case "upsert":
				if msg.ID != "job-b" {
					t.Fatalf("upsert id = %s, want job-b", msg.ID)
				}
				upsert++
			default:
				t.Fatalf("frame type %q in %q, want row frames and one data-status", msg.Type, got)
			}
		}
		if status != 1 || upsert != 1 {
			t.Fatalf("frames = %q, want one job-b upsert and one data-status", got)
		}
	})

	t.Run("second socket", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}, nil)
		text := ""
		fx.hub.server.SetDataStatus(func() string { return text })
		first := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, first), `{"type":"data-status","text":""}`)

		text = "Data is stale"
		second := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, second), `{"type":"data-status","text":"Data is stale"}`)

		fx.hub.Refresh(context.Background())
		got := awaitRawFrames(t, first)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":"Data is stale"}` {
			t.Fatalf("frames = %q, want one stale data-status", got)
		}
	})

	t.Run("store text", func(t *testing.T) {
		api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}
		cs := newCountedStore(t, api)
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetDataStatus(cs.store.DataStatusText)
		frames := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)

		cs.ageActiveClock(t)
		fx.hub.Refresh(context.Background())
		expectRawQuiet(t, frames)

		cs.brokerDownPastMinute(t)
		fx.hub.Refresh(context.Background())
		got := awaitRawFrames(t, frames)
		if len(got) != 1 || got[0] != `{"type":"data-status","text":"Data is stale"}` {
			t.Fatalf("frames = %q, want one stale data-status", got)
		}

		second := dialLiveRaw(t, fx)
		assertOpeningStatus(t, awaitRawFrames(t, second), `{"type":"data-status","text":"Data is stale"}`)
	})

	t.Run("unknown page", func(t *testing.T) {
		fx := newLiveFixture(t, &viewClient{}, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, fx.srv.URL+"/live?page=other", nil)
		if err == nil {
			conn.Close(websocket.StatusNormalClosure, "")
			t.Fatal("page=other upgraded")
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.TrimSpace(string(body)) != "unknown page" {
			t.Fatalf("body = %q, want unknown page", body)
		}
	})
}

func assertOpeningStatus(t *testing.T, frames []string, status string) {
	t.Helper()
	if len(frames) != 2 {
		t.Fatalf("frames = %q, want snapshot then %s", frames, status)
	}
	var msg LiveMessage
	if err := json.Unmarshal([]byte(frames[0]), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "snapshot" {
		t.Fatalf("first frame = %s, want snapshot", frames[0])
	}
	if frames[1] != status {
		t.Fatalf("second frame = %s, want %s", frames[1], status)
	}
}

func TestLiveHubEmptySnapshot(t *testing.T) {
	api := &viewClient{}
	fx := newLiveFixture(t, api, nil)
	_, frames := fx.dial(t)

	msg := awaitLive(t, frames)
	assertSnapshotContains(t, msg, `id="queue-live"`, "No pending print jobs.")
	if strings.Contains(msg.HTML, "<table>") || strings.Contains(msg.HTML, `id="job-`) {
		t.Fatalf("empty snapshot has a table or a job:\n%s", msg.HTML)
	}

	api.jobs = []printago.PrintJob{liveJob("job-added", "Added")}
	fx.hub.Refresh(context.Background())

	got := awaitFrames(t, frames)
	if len(got) != 1 || got[0].Type != "snapshot" || !strings.Contains(got[0].HTML, `id="job-job-added"`) {
		t.Fatalf("frames = %#v, want one snapshot containing the new job", got)
	}
}

func TestLiveHubJobUpsertAndRemove(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha job")}}
	fx := newLiveFixture(t, api, nil)
	_, first := fx.dial(t)

	msg := awaitLive(t, first)
	assertSnapshotContains(t, msg, `id="queue-live"`, `id="job-job-a"`)

	api.jobs = append(api.jobs, liveJob("job-b", "Beta job"))
	fx.hub.Refresh(context.Background())
	frames := awaitFrames(t, first)
	upsert, ok := liveFrame(frames, "upsert", "job-b")
	if !ok || upsert.Section != "normal" || !strings.Contains(upsert.HTML, `id="job-job-b"`) {
		t.Fatalf("frames = %#v, want an upsert for job-b", frames)
	}

	_, second := fx.dial(t)
	secondSnap := awaitLive(t, second)
	assertSnapshotContains(t, secondSnap, `id="job-job-a"`, `id="job-job-b"`)

	api.jobs = []printago.PrintJob{liveJob("job-a", "Alpha job")}
	fx.hub.Refresh(context.Background())
	firstFrames := awaitFrames(t, first)
	secondFrames := awaitFrames(t, second)
	if _, ok := liveFrame(firstFrames, "remove", "job-b"); !ok {
		t.Fatalf("first frames = %#v, want remove job-b", firstFrames)
	}
	if _, ok := liveFrame(secondFrames, "remove", "job-b"); !ok {
		t.Fatalf("second frames = %#v, want remove job-b", secondFrames)
	}

	api.jobs = nil
	fx.hub.Refresh(context.Background())
	firstFrames = awaitFrames(t, first)
	secondFrames = awaitFrames(t, second)
	assertEmptySnapshot(t, firstFrames)
	assertEmptySnapshot(t, secondFrames)
}

func TestPrintersLiveLoadErrorThenRecovery(t *testing.T) {
	t.Run("printers", func(t *testing.T) {
		api := &viewClient{printersErr: errors.New("disk full")}
		fx := newLiveFixture(t, api, nil)
		_, frames := fx.dialPage(t, "printers")

		msg := awaitLive(t, frames)
		assertSnapshotContains(t, msg, `id="printers-live"`, "Failed to load printers: disk full")
		if strings.Contains(msg.HTML, "<article") || strings.Contains(msg.HTML, `class="printer"`) {
			t.Fatalf("load error rendered article.printer:\n%s", msg.HTML)
		}

		api.printersErr = nil
		api.printers = []printago.Printer{livePrinter("alpha", "Alpha", false)}
		fx.hub.Refresh(context.Background())

		got := awaitFrames(t, frames)
		snap, badge, saw := snapshotAndBadge(t, got)
		if !saw || badge != "" {
			t.Fatalf("frames = %#v, want the badge cleared for a turned-off printer", got)
		}
		html := snap.HTML
		if !strings.Contains(html, `id="printers-live"`) ||
			!strings.Contains(html, `id="printer-alpha"`) ||
			strings.Contains(html, "Failed to load printers: disk full") {
			t.Fatalf("recovery snapshot = %s", html)
		}
	})

	t.Run("jobs", func(t *testing.T) {
		const thumb = "https://cdn.example/active.png"
		offJob := "job-off"
		runJob := "job-run"
		empty := ""
		partID := "part-run"
		api := newAssignedClient(
			printago.Printer{ID: "p-off", Name: "Down", IsOnline: false, PrintingJobID: &offJob},
			printago.Printer{ID: "p-idle", Name: "Idle", IsOnline: true, PrintingJobID: &empty, ConfirmedReady: true},
			printago.Printer{ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob, ConfirmedReady: true},
		)
		api.jobsErr = errors.New("disk full")
		fx := newLiveFixture(t, api, nil)
		fx.hub.server.SetPrinterStats(idleStats("p-idle"))
		_, frames := fx.dialPage(t, "printers")

		msg := awaitLive(t, frames)
		assertSnapshotContains(t, msg, `id="printers-live"`, "Failed to load print jobs: disk full")
		if strings.Contains(msg.HTML, "job-thumbnail") || strings.Contains(msg.HTML, "<img") {
			t.Fatalf("job-load failure showed a thumbnail:\n%s", msg.HTML)
		}
		if !strings.Contains(msg.HTML, `id="printer-p-off"`) || !strings.Contains(msg.HTML, `data-status="offline"`) ||
			!strings.Contains(msg.HTML, `id="printer-p-idle"`) || !strings.Contains(msg.HTML, `data-status="unmatched"`) ||
			!strings.Contains(msg.HTML, `id="printer-p-run"`) || !strings.Contains(msg.HTML, `data-status="running"`) {
			t.Fatalf("job-load failure is not the degraded blocks:\n%s", msg.HTML)
		}

		api.jobsErr = nil
		api.activeJobs = []printago.PrintJob{{
			ID:                runJob,
			Status:            "printing",
			PartID:            &partID,
			BuildThumbnailURI: uriPtr(thumb),
		}}
		fx.hub.Refresh(context.Background())

		got := awaitFrames(t, frames)
		snap, badge, saw := snapshotAndBadge(t, got)
		if !saw || badge != "next printer available in\n0 minutes" {
			t.Fatalf("frames = %#v, want the idle printer in the badge", got)
		}
		html := snap.HTML
		if strings.Contains(html, "Failed to load print jobs:") {
			t.Fatalf("recovery snapshot kept the job-load banner:\n%s", html)
		}
		running := articleByID(t, html, "printer-p-run")
		if !strings.Contains(running, `<img class="job-thumbnail" src="`+thumb+`"`) {
			t.Fatalf("running printer = %s, want thumbnail %s", running, thumb)
		}
	})
}

func TestLiveHubLoadErrorThenRecovery(t *testing.T) {
	api := &viewClient{jobsErr: errors.New("disk full")}
	fx := newLiveFixture(t, api, nil)
	_, frames := fx.dial(t)

	msg := awaitLive(t, frames)
	assertSnapshotContains(t, msg, "Failed to load print jobs: disk full")
	if strings.Contains(msg.HTML, `id="job-`) {
		t.Fatalf("failed first snapshot contains a job:\n%s", msg.HTML)
	}

	api.jobsErr = nil
	api.jobs = []printago.PrintJob{liveJob("job-back", "Back")}
	fx.hub.Refresh(context.Background())

	got := awaitFrames(t, frames)
	snap, badge, saw := snapshotAndBadge(t, got)
	if !saw || badge != "" {
		t.Fatalf("frames = %#v, want an empty badge when no printer is turned on", got)
	}
	if !strings.Contains(snap.HTML, `id="job-job-back"`) || strings.Contains(snap.HTML, `class="error"`) {
		t.Fatalf("recovery snapshot = %s", snap.HTML)
	}
}

func TestLiveHubLoadErrorKeepsRows(t *testing.T) {
	tests := []struct {
		name   string
		set    func(*viewClient)
		banner string
	}{
		{
			name:   "jobs",
			set:    func(api *viewClient) { api.jobsErr = errors.New("disk full") },
			banner: "Failed to load print jobs: disk full",
		},
		{
			name:   "printers",
			set:    func(api *viewClient) { api.printersErr = errors.New("disk full") },
			banner: "Failed to load printers: disk full",
		},
		{
			name:   "slots",
			set:    func(api *viewClient) { api.slotsErr = errors.New("disk full") },
			banner: "Failed to load printer slots: disk full",
		},
		{
			name:   "materials",
			set:    func(api *viewClient) { api.materialsErr = errors.New("disk full") },
			banner: "Failed to load materials: disk full",
		},
		{
			name:   "variants",
			set:    func(api *viewClient) { api.variantsErr = errors.New("disk full") },
			banner: "Failed to load material variants: disk full",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			api := &viewClient{jobs: []printago.PrintJob{liveJob("job-keep", "Kept")}}
			fx := newLiveFixture(t, api, nil)
			_, frames := fx.dial(t)
			awaitLive(t, frames)

			test.set(api)
			fx.hub.Refresh(context.Background())

			got := awaitFrames(t, frames)
			if len(got) != 1 || got[0].Type != "snapshot" {
				t.Fatalf("frames = %#v, want one snapshot", got)
			}
			html := got[0].HTML
			if !strings.Contains(html, test.banner) || !strings.Contains(html, `id="job-job-keep"`) {
				t.Fatalf("snapshot = %s", html)
			}
		})
	}
}

func TestRefreshCancelledContextKeepsView(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-keep", "Kept")}}
	fx := newLiveFixture(t, api, nil)
	_, frames := fx.dial(t)
	opening := awaitLive(t, frames)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api.jobs = nil
	api.jobsErr = errors.New("disk full")
	fx.hub.Refresh(ctx)

	assertViewUnchanged(t, fx.hub, opening)
	expectQuiet(t, frames)
}

// gateJobs blocks the queue read of the refresh under test until ctx is canceled, then returns ctx.Err().
// Opening the socket reads jobs for the queue view and again for the printers view.
type gateJobs struct {
	*viewClient
	mu      sync.Mutex
	n       int
	entered chan struct{}
	release chan struct{}
	signal  sync.Once
}

func (c *gateJobs) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.mu.Lock()
	c.n++
	n := c.n
	c.mu.Unlock()
	if n >= 3 {
		c.signal.Do(func() { close(c.entered) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	return c.viewClient.GetPrintJobs(ctx)
}

func TestRefreshCancelDuringReadKeepsView(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-keep", "Kept")}}
	gate := &gateJobs{
		viewClient: api,
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	t.Cleanup(func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
	})
	srv := newSwitchServer(t, gate, &stubScheduler{})
	hub := NewHub(srv)
	runCtx, runCancel := context.WithCancel(context.Background())
	t.Cleanup(runCancel)
	go hub.Start(runCtx)
	ts := newLiveHTTP(t, srv)
	frames := dialQueue(t, ts)
	opening := awaitLive(t, frames)

	refreshCtx, refreshCancel := context.WithCancel(context.Background())
	defer refreshCancel()
	done := make(chan struct{})
	go func() {
		hub.Refresh(refreshCtx)
		close(done)
	}()
	select {
	case <-gate.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not start reading")
	}
	refreshCancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not return after cancel")
	}

	assertViewUnchanged(t, hub, opening)
	expectQuiet(t, frames)
}

func assertViewUnchanged(t *testing.T, hub *Hub, opening LiveMessage) {
	t.Helper()
	hub.mu.Lock()
	view := hub.view
	hub.mu.Unlock()
	if view == nil || view.SnapshotHTML != opening.HTML || strings.Contains(view.Banner, "Failed to load") {
		banner, html := "", ""
		if view != nil {
			banner = view.Banner
			html = view.SnapshotHTML
		}
		t.Fatalf("view banner %q html %s", banner, html)
	}
}

func TestLiveSocketSurvivesWriteTimeout(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-slow", "Slow")}}
	srv := newViewServer(t, api, nil)
	hub := NewHub(srv)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{
		Handler:      srv.routes(),
		ReadTimeout:  200 * time.Millisecond,
		WriteTimeout: 200 * time.Millisecond,
	}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() { _ = httpSrv.Close() })

	dialCtx, dialCancel := context.WithCancel(context.Background())
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, "http://"+ln.Addr().String()+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	frames := collectLive(t, conn)
	awaitLive(t, frames)

	time.Sleep(500 * time.Millisecond)
	api.jobs = append(api.jobs, liveJob("job-later", "Later"))
	hub.Refresh(context.Background())

	got := awaitFrames(t, frames)
	if _, ok := liveFrame(got, "upsert", "job-later"); !ok {
		if len(got) != 1 || got[0].Type != "snapshot" || !strings.Contains(got[0].HTML, `id="job-job-later"`) {
			t.Fatalf("frames = %#v, want a frame containing the new job after silence", got)
		}
	}
}

func TestLiveHubOrigin(t *testing.T) {
	fx := newLiveFixture(t, &viewClient{}, nil)
	u, err := url.Parse(fx.srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("same host", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, fx.srv.URL+"/live?page=queue", &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {"http://" + u.Host}},
		})
		if err != nil {
			t.Fatalf("same-host origin: %v", err)
		}
		conn.Close(websocket.StatusNormalClosure, "")
	})

	t.Run("other site", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, fx.srv.URL+"/live?page=queue", &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {"http://evil.example"}},
		})
		if err == nil {
			conn.Close(websocket.StatusNormalClosure, "")
			t.Fatal("foreign origin upgraded")
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
	})
}

func TestLiveHubStalledWriteDoesNotBlockRefresh(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-keep", "Kept")}}
	srv := newViewServer(t, api, nil)
	hub := NewHub(srv)
	hub.SetWriteTimeout(200 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)

	ts := httptest.NewUnstartedServer(srv.routes())
	stall := &stallListener{Listener: ts.Listener}
	ts.Listener = stall
	ts.Start()
	t.Cleanup(ts.Close)

	dialCtx, dialCancel := context.WithCancel(context.Background())
	defer dialCancel()
	reader, _, err := websocket.Dial(dialCtx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(websocket.StatusNormalClosure, "")
	frames := collectLive(t, reader)
	awaitLive(t, frames)

	stalledCtx, stalledCancel := context.WithCancel(context.Background())
	defer stalledCancel()
	stalled, _, err := websocket.Dial(stalledCtx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close(websocket.StatusGoingAway, "")
	snapTimer := time.AfterFunc(2*time.Second, func() {
		_ = stalled.Close(websocket.StatusGoingAway, "")
	})
	if _, _, err := stalled.Read(context.Background()); err != nil {
		t.Fatalf("stalled snapshot: %v", err)
	}
	if _, _, err := stalled.Read(context.Background()); err != nil {
		t.Fatalf("stalled data-status: %v", err)
	}
	snapTimer.Stop()
	stall.stallLast(t)

	api.jobs = append(api.jobs, liveJob("job-later", "Later"))
	done := make(chan struct{})
	go func() {
		hub.Refresh(context.Background())
		close(done)
	}()

	got := awaitFrames(t, frames)
	if _, ok := liveFrame(got, "upsert", "job-later"); !ok {
		t.Fatalf("frames = %#v, want job-later while the other peer is not reading", got)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Refresh blocked by a peer that stopped reading")
	}

	errc := make(chan error, 1)
	go func() {
		_, _, readErr := stalled.Read(context.Background())
		errc <- readErr
	}()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("timed-out peer stayed open")
		}
	case <-time.After(time.Second):
		t.Fatal("timed-out peer stayed open")
	}
}

func TestLiveHubOverlappingRefreshWritesInCommitOrder(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}
	fx := newLiveFixture(t, api, nil)
	_, frames := fx.dial(t)
	awaitLive(t, frames)

	entered, release := pauseNextLiveWrite(t, fx.hub)
	api.jobs = []printago.PrintJob{liveJob("job-a", "Alpha"), liveJob("job-b", "Beta")}
	firstDone := make(chan struct{})
	go func() {
		fx.hub.Refresh(context.Background())
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("older refresh did not reach the socket write")
	}

	api.jobs = []printago.PrintJob{liveJob("job-a", "Alpha"), liveJob("job-c", "Gamma")}
	secondDone := make(chan struct{})
	go func() {
		fx.hub.Refresh(context.Background())
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("newer refresh blocked behind the older socket write")
	}
	release()
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("older refresh did not finish")
	}

	got := awaitFrames(t, frames)
	bAt, cAt := -1, -1
	for i, msg := range got {
		if msg.Type == "upsert" && msg.ID == "job-b" {
			bAt = i
		}
		if msg.Type == "upsert" && msg.ID == "job-c" {
			cAt = i
		}
	}
	if bAt < 0 || cAt < 0 || bAt > cAt {
		t.Fatalf("frames = %#v, want job-b upsert before job-c upsert", got)
	}
}

// blockingThenStale blocks the queue read of the refresh under test and returns the old job list.
// Opening the socket reads jobs twice. Later calls return the job list that includes job-b.
type blockingThenStale struct {
	*viewClient
	mu      sync.Mutex
	n       int
	entered chan struct{}
	release chan struct{}
	signal  sync.Once
}

func (c *blockingThenStale) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.mu.Lock()
	c.n++
	n := c.n
	c.mu.Unlock()
	switch n {
	case 1, 2:
		return []printago.PrintJob{liveJob("job-a", "Alpha")}, nil
	case 3:
		c.signal.Do(func() { close(c.entered) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
		}
		return []printago.PrintJob{liveJob("job-a", "Alpha")}, nil
	default:
		return []printago.PrintJob{liveJob("job-a", "Alpha"), liveJob("job-b", "Beta")}, nil
	}
}

func TestLiveHubReadDoesNotHoldLock(t *testing.T) {
	api := &viewClient{}
	gate := &blockingThenStale{
		viewClient: api,
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	t.Cleanup(func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
	})
	srv := newSwitchServer(t, gate, &stubScheduler{})
	hub := NewHub(srv)
	runCtx, runCancel := context.WithCancel(context.Background())
	t.Cleanup(runCancel)
	go hub.Start(runCtx)
	ts := newLiveHTTP(t, srv)

	dialCtx, dialCancel := context.WithCancel(context.Background())
	t.Cleanup(dialCancel)
	conn, _, err := websocket.Dial(dialCtx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	frames := collectLive(t, conn)
	awaitLive(t, frames)

	staleDone := make(chan struct{})
	go func() {
		hub.Refresh(context.Background())
		close(staleDone)
	}()
	select {
	case <-gate.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not start reading")
	}
	if !hub.mu.TryLock() {
		t.Fatal("Hub.mu held during GetPrintJobs")
	}
	hub.mu.Unlock()

	hub.Refresh(context.Background())
	got := awaitFrames(t, frames)
	if _, ok := liveFrame(got, "upsert", "job-b"); !ok {
		if len(got) != 1 || !strings.Contains(got[0].HTML, `id="job-job-b"`) {
			t.Fatalf("frames = %#v, want job-b published while the older read is still in flight", got)
		}
	}

	close(gate.release)
	select {
	case <-staleDone:
	case <-time.After(2 * time.Second):
		t.Fatal("older refresh did not finish")
	}
	hub.mu.Lock()
	html := ""
	if hub.view != nil {
		html = hub.view.SnapshotHTML
	}
	hub.mu.Unlock()
	if !strings.Contains(html, `id="job-job-b"`) {
		t.Fatalf("older read overwrote the newer view:\n%s", html)
	}
	expectQuiet(t, frames)
}

func TestLiveHubSnapshotQueuedBeforeDiff(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha")}}
	fx := newLiveFixture(t, api, nil)
	entered, release := pauseNextLiveWrite(t, fx.hub)

	dialCtx, dialCancel := context.WithCancel(context.Background())
	t.Cleanup(dialCancel)
	dialed := make(chan *websocket.Conn, 1)
	go func() {
		conn, resp, err := websocket.Dial(dialCtx, fx.srv.URL+"/live?page=queue", nil)
		if err != nil {
			if resp != nil && resp.Body != nil {
				resp.Body.Close()
			}
			dialed <- nil
			return
		}
		dialed <- conn
	}()
	var conn *websocket.Conn
	select {
	case conn = <-dialed:
	case <-time.After(2 * time.Second):
		t.Fatal("dial blocked before the snapshot write")
	}
	if conn == nil {
		t.Fatal("dial failed")
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	frames := collectLive(t, conn)

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot was not written through the ordered queue")
	}

	api.jobs = []printago.PrintJob{liveJob("job-a", "Alpha"), liveJob("job-b", "Beta")}
	refreshed := make(chan struct{})
	go func() {
		fx.hub.Refresh(context.Background())
		close(refreshed)
	}()
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh blocked behind the snapshot write")
	}
	release()

	first := awaitLive(t, frames)
	assertSnapshotContains(t, first, `id="job-job-a"`)
	if strings.Contains(first.HTML, `id="job-job-b"`) {
		t.Fatalf("snapshot already contains the later job:\n%s", first.HTML)
	}
	got := awaitFrames(t, frames)
	if _, ok := liveFrame(got, "upsert", "job-b"); !ok {
		t.Fatalf("frames = %#v, want upsert job-b after the snapshot", got)
	}
}

func TestLiveHubStalledWriteDoesNotBlockNextDiff(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-keep", "Kept")}}
	srv := newViewServer(t, api, nil)
	hub := NewHub(srv)
	hub.SetWriteTimeout(5 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)

	ts := httptest.NewUnstartedServer(srv.routes())
	stall := &stallListener{Listener: ts.Listener}
	ts.Listener = stall
	ts.Start()
	t.Cleanup(ts.Close)

	dialCtx, dialCancel := context.WithCancel(context.Background())
	defer dialCancel()
	reader, _, err := websocket.Dial(dialCtx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(websocket.StatusNormalClosure, "")
	frames := collectLive(t, reader)
	awaitLive(t, frames)

	stalledCtx, stalledCancel := context.WithCancel(context.Background())
	defer stalledCancel()
	stalled, _, err := websocket.Dial(stalledCtx, ts.URL+"/live?page=queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close(websocket.StatusGoingAway, "")
	snapTimer := time.AfterFunc(2*time.Second, func() {
		_ = stalled.Close(websocket.StatusGoingAway, "")
	})
	if _, _, err := stalled.Read(context.Background()); err != nil {
		t.Fatalf("stalled snapshot: %v", err)
	}
	if _, _, err := stalled.Read(context.Background()); err != nil {
		t.Fatalf("stalled data-status: %v", err)
	}
	snapTimer.Stop()

	entered := make(chan struct{})
	var once sync.Once
	stall.onLastStall(func() {
		once.Do(func() {
			if !hub.mu.TryLock() {
				t.Errorf("Hub.mu held during a socket write")
			} else {
				hub.mu.Unlock()
			}
			close(entered)
		})
	})
	stall.stallLast(t)

	api.jobs = []printago.PrintJob{liveJob("job-keep", "Kept"), liveJob("job-later", "Later")}
	firstDone := make(chan struct{})
	go func() {
		hub.Refresh(context.Background())
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled write did not start")
	}
	if _, ok := liveFrame(awaitFrames(t, frames), "upsert", "job-later"); !ok {
		t.Fatal("reader missed job-later while the other peer was stalled")
	}

	api.jobs = []printago.PrintJob{
		liveJob("job-keep", "Kept"),
		liveJob("job-later", "Later"),
		liveJob("job-third", "Third"),
	}
	secondDone := make(chan struct{})
	go func() {
		hub.Refresh(context.Background())
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("next refresh blocked behind a stalled socket write")
	}
	if _, ok := liveFrame(awaitFrames(t, frames), "upsert", "job-third"); !ok {
		t.Fatal("reader missed job-third while the other peer was still stalled")
	}
}

// stallListener blocks a later write on one accepted socket.
// A peer that stops reading fills the kernel buffer; this stands in for that
// block so the test does not depend on the host's socket buffer size.
type stallListener struct {
	net.Listener
	mu    sync.Mutex
	conns []*stallConn
}

func (l *stallListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	sc := &stallConn{Conn: c, closed: make(chan struct{})}
	l.mu.Lock()
	l.conns = append(l.conns, sc)
	l.mu.Unlock()
	return sc, nil
}

func (l *stallListener) stallLast(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.conns) != 2 {
		t.Fatalf("accepted %d conns, want 2", len(l.conns))
	}
	l.conns[1].stall.Store(true)
}

func (l *stallListener) onLastStall(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conns[len(l.conns)-1].onStall = fn
}

type stallConn struct {
	net.Conn
	stall   atomic.Bool
	closed  chan struct{}
	once    sync.Once
	onStall func()
}

func (c *stallConn) Write(p []byte) (int, error) {
	if c.stall.Load() {
		if c.onStall != nil {
			c.onStall()
		}
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *stallConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestLiveHubIgnoresClientText(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha job")}}
	fx := newLiveFixture(t, api, nil)
	conn, frames := fx.dial(t)
	awaitLive(t, frames)

	writeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := conn.Write(writeCtx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatal(err)
	}

	api.jobs = append(api.jobs, liveJob("job-b", "Beta job"))
	fx.hub.Refresh(context.Background())
	got := awaitFrames(t, frames)
	if _, ok := liveFrame(got, "upsert", "job-b"); !ok {
		t.Fatalf("frames = %#v, want the socket still open for an upsert", got)
	}
}

func TestLiveHubPing(t *testing.T) {
	api := &viewClient{}
	srv := newViewServer(t, api, nil)
	hub := NewHub(srv)
	if hub.pingEvery != 30*time.Second {
		t.Fatalf("ping interval = %s, want 30s", hub.pingEvery)
	}
	hub.SetPingInterval(20 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)
	ts := newLiveHTTP(t, srv)

	pinged := make(chan struct{}, 1)
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, ts.URL+"/live?page=queue", &websocket.DialOptions{
		OnPingReceived: func(context.Context, []byte) bool {
			select {
			case pinged <- struct{}{}:
			default:
			}
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	readCtx, readCancel := context.WithCancel(context.Background())
	defer readCancel()
	go func() {
		for {
			if _, _, readErr := conn.Read(readCtx); readErr != nil {
				return
			}
		}
	}()

	select {
	case <-pinged:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for a ping")
	}
}

func TestLiveHubFilamentUpsert(t *testing.T) {
	variantID := "var-crimson"
	color := "#CC0000FF"
	api := &viewClient{
		jobs: []printago.PrintJob{{
			ID:       "job-fil",
			PartName: "Widget",
			Priority: 100,
			MaterialAssignments: printago.MaterialAssignments{
				"0": {{VariantID: "var-crimson", MaterialID: "mat-pla"}},
			},
		}},
		printers: []printago.Printer{
			{ID: "p-alpha", Name: "Alpha"},
			{ID: "p-zulu", Name: "Zulu"},
		},
		slots: []printago.PrinterSlot{{
			ID:        "slot-1",
			PrinterID: "p-alpha",
			VariantID: &variantID,
		}},
		materials: []printago.Material{{
			ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{
			ID: "var-crimson", MaterialID: "mat-pla", Name: "Crimson", Color: &color,
		}},
	}
	fx := newLiveFixture(t, api, &smartqueue.Plan{})
	_, frames := fx.dial(t)
	first := awaitLive(t, frames)
	assertSnapshotContains(t, first, "Alpha")
	if strings.Contains(first.HTML, "Zulu") {
		t.Fatalf("first snapshot already names Zulu:\n%s", first.HTML)
	}

	api.slots[0].PrinterID = "p-zulu"
	fx.hub.Refresh(context.Background())

	got := awaitFrames(t, frames)
	if len(got) != 1 || got[0].Type != "upsert" || got[0].ID != "job-fil" {
		t.Fatalf("frames = %#v, want one upsert", got)
	}
	if !strings.Contains(got[0].HTML, "Zulu") || strings.Contains(got[0].HTML, "Alpha") {
		t.Fatalf("upsert html = %s", got[0].HTML)
	}
}

func TestLiveHubApplyPrintJob(t *testing.T) {
	const (
		jobID      = "job-mqtt"
		filament   = "Magenta"
		previewURL = "https://cdn.example/build-kept.png"
	)
	buildThumb := previewURL
	partThumb := "https://cdn.example/part-kept.png"
	color := "#CC0000FF"
	api := &viewClient{
		jobs: []printago.PrintJob{{
			ID:                jobID,
			PartName:          "Clip",
			Status:            "pending",
			QueueOrder:        1,
			Priority:          100,
			BuildThumbnailURI: &buildThumb,
			ThumbnailURI:      &partThumb,
			PartBuild: &printago.PartBuild{
				ID: "build-1",
				MaterialAssignments: printago.MaterialAssignments{
					"0": {{VariantID: "var-magenta", MaterialID: "mat-pla"}},
				},
			},
		}},
		materials: []printago.Material{{
			ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{
			ID: "var-magenta", MaterialID: "mat-pla", Name: filament, Color: &color,
		}},
	}
	store := printago.NewStore(api)
	store.Connected(context.Background())

	stub := &stubScheduler{}
	srv := newSwitchServer(t, store, stub)
	hub := NewHub(srv)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go hub.Start(ctx)
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	fx := &liveFixture{stub: stub, hub: hub, srv: ts}

	_, frames := fx.dial(t)
	snap := awaitLive(t, frames)
	assertSnapshotContains(t, snap, `id="job-`+jobID+`"`, filament, `src="`+previewURL+`"`)

	payload := `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {"job-mqtt": {"id": "job-mqtt", "partName": "Hook"}},
		"changes": {}
	}`
	if err := store.Apply("stores/store-1/entities/print_jobs", []byte(payload)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	fx.hub.Refresh(context.Background())

	got := awaitFrames(t, frames)
	upsert, ok := liveFrame(got, "upsert", jobID)
	if !ok {
		t.Fatalf("frames = %#v, want an upsert for %s", got, jobID)
	}
	if !strings.Contains(upsert.HTML, filament) {
		t.Fatalf("upsert lost the filament label:\n%s", upsert.HTML)
	}
	if !strings.Contains(upsert.HTML, `src="`+previewURL+`"`) {
		t.Fatalf("upsert lost the preview URL:\n%s", upsert.HTML)
	}
	if strings.Contains(upsert.HTML, partThumb) {
		t.Fatalf("upsert preview is not the kept build thumbnail:\n%s", upsert.HTML)
	}
	if !strings.Contains(upsert.HTML, "Hook") || strings.Contains(upsert.HTML, ">Clip<") {
		t.Fatalf("upsert part name:\n%s", upsert.HTML)
	}
}

func TestLiveHubPlanErrorSnapshot(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-plan", "Planned")}}
	plan := &smartqueue.Plan{Rows: map[string]smartqueue.Row{
		"job-plan": {PrinterID: "p-alpha", PrinterName: "Alpha", Status: smartqueue.StatusAssigned},
	}}
	fx := newLiveFixture(t, api, plan)
	_, frames := fx.dial(t)
	first := awaitLive(t, frames)
	assertSnapshotContains(t, first, `class="assignment">Alpha`)
	if strings.Contains(first.HTML, `class="error"`) {
		t.Fatalf("first snapshot has an error:\n%s", first.HTML)
	}

	plan.Err = "reservations failed"
	fx.hub.PlanListener()(plan)

	msg := awaitLive(t, frames)
	if msg.Type != "snapshot" {
		t.Fatalf("type = %q, want snapshot", msg.Type)
	}
	if !strings.Contains(msg.HTML, "reservations failed") || !strings.Contains(msg.HTML, `class="assignment">Alpha`) {
		t.Fatalf("snapshot = %s", msg.HTML)
	}
	if fx.stub.enables != 0 || fx.stub.disables != 0 || len(fx.stub.prioritized) != 0 {
		t.Fatalf("listener called enable/disable/prioritize: %+v", fx.stub)
	}
}

func TestLiveHubPlanListenerDoesNotBlockOrRead(t *testing.T) {
	api := &viewClient{jobs: []printago.PrintJob{liveJob("job-a", "Alpha job")}}
	stub := &stubScheduler{}
	srv := newSwitchServer(t, api, stub)
	hub := NewHub(srv)
	listener := hub.PlanListener()

	done := make(chan struct{})
	go func() {
		listener(nil)
		listener(&smartqueue.Plan{Err: "again"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("plan listener blocked")
	}
	if calls := api.callList(); len(calls) != 0 {
		t.Fatalf("listener calls = %v, want no REST read", calls)
	}
	if stub.enables != 0 || stub.disables != 0 || len(stub.prioritized) != 0 {
		t.Fatalf("listener called enable/disable/prioritize: %+v", stub)
	}
}

type liveFixture struct {
	api  *viewClient
	stub *stubScheduler
	hub  *Hub
	srv  *httptest.Server
}

func newLiveFixture(t *testing.T, api *viewClient, plan *smartqueue.Plan) *liveFixture {
	t.Helper()
	stub := &stubScheduler{plan: plan}
	srv := newSwitchServer(t, api, stub)
	hub := NewHub(srv)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go hub.Start(ctx)
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	return &liveFixture{api: api, stub: stub, hub: hub, srv: ts}
}

func newLiveHTTP(t *testing.T, srv *Server) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	return ts
}

func (f *liveFixture) dial(t *testing.T) (*websocket.Conn, <-chan LiveMessage) {
	t.Helper()
	return f.dialPage(t, "queue")
}

func (f *liveFixture) dialPage(t *testing.T, page string) (*websocket.Conn, <-chan LiveMessage) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn, resp, err := websocket.Dial(ctx, f.srv.URL+"/live?page="+page, nil)
	if err != nil {
		body := ""
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(resp.Body)
			body = string(b)
			resp.Body.Close()
		}
		t.Fatalf("dial: %v body %s", err, body)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	return conn, collectLive(t, conn)
}

// collectLive reads frames until the test ends.
// Canceling a coder/websocket read closes the socket, so timeouts stay off that context.
func collectLive(t *testing.T, conn *websocket.Conn) <-chan LiveMessage {
	t.Helper()
	out := make(chan LiveMessage, 8)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer close(out)
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg LiveMessage
			if unmarshalErr := json.Unmarshal(data, &msg); unmarshalErr != nil {
				return
			}
			select {
			case out <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func dialLiveRaw(t *testing.T, fx *liveFixture) <-chan string {
	t.Helper()
	return dialLivePageRaw(t, fx, "queue")
}

func dialLivePageRaw(t *testing.T, fx *liveFixture, page string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn, resp, err := websocket.Dial(ctx, fx.srv.URL+"/live?page="+page, nil)
	if err != nil {
		body := ""
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(resp.Body)
			body = string(b)
			resp.Body.Close()
		}
		t.Fatalf("dial: %v body %s", err, body)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	out := make(chan string, 8)
	go func() {
		defer close(out)
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			select {
			case out <- string(data):
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func awaitRawFrames(t *testing.T, frames <-chan string) []string {
	t.Helper()
	var msgs []string
	select {
	case msg, ok := <-frames:
		if !ok {
			t.Fatal("socket closed")
		}
		msgs = append(msgs, msg)
	case <-time.After(2 * time.Second):
		return nil
	}
	for {
		select {
		case msg, ok := <-frames:
			if !ok {
				t.Fatal("socket closed")
			}
			msgs = append(msgs, msg)
		case <-time.After(50 * time.Millisecond):
			return msgs
		}
	}
}

func expectRawQuiet(t *testing.T, frames <-chan string) {
	t.Helper()
	select {
	case msg, ok := <-frames:
		if !ok {
			t.Fatal("socket closed")
		}
		t.Fatalf("unexpected frame: %s", msg)
	case <-time.After(200 * time.Millisecond):
	}
}

func awaitLive(t *testing.T, frames <-chan LiveMessage) LiveMessage {
	t.Helper()
	select {
	case msg, ok := <-frames:
		if !ok {
			t.Fatal("socket closed")
		}
		// Opening sockets queue data-status immediately after the snapshot.
		// A later snapshot is not followed by that frame when the text is unchanged.
		if msg.Type == "snapshot" {
			select {
			case next, ok := <-frames:
				if !ok {
					t.Fatal("socket closed")
				}
				if next.Type != "data-status" {
					t.Fatalf("frame after snapshot = %+v, want data-status", next)
				}
			case <-time.After(200 * time.Millisecond):
			}
		}
		return msg
	case <-time.After(3 * time.Second):
		t.Fatal("no frame")
	}
	return LiveMessage{}
}

func awaitFrames(t *testing.T, frames <-chan LiveMessage) []LiveMessage {
	t.Helper()
	var msgs []LiveMessage
	select {
	case msg, ok := <-frames:
		if !ok {
			t.Fatal("socket closed")
		}
		msgs = append(msgs, msg)
	case <-time.After(2 * time.Second):
		return nil
	}
	for {
		select {
		case msg, ok := <-frames:
			if !ok {
				t.Fatal("socket closed")
			}
			msgs = append(msgs, msg)
		case <-time.After(50 * time.Millisecond):
			return msgs
		}
	}
}

func assertSnapshotContains(t *testing.T, msg LiveMessage, parts ...string) {
	t.Helper()
	if msg.Type != "snapshot" {
		t.Fatalf("type = %q, want snapshot (%+v)", msg.Type, msg)
	}
	for _, part := range parts {
		if !strings.Contains(msg.HTML, part) {
			t.Fatalf("snapshot missing %q:\n%s", part, msg.HTML)
		}
	}
}

func assertEmptySnapshot(t *testing.T, frames []LiveMessage) {
	t.Helper()
	if len(frames) != 1 || frames[0].Type != "snapshot" || !strings.Contains(frames[0].HTML, "No pending print jobs.") {
		t.Fatalf("frames = %#v, want one empty snapshot", frames)
	}
}

func liveFrame(frames []LiveMessage, kind, id string) (LiveMessage, bool) {
	for _, msg := range frames {
		if msg.Type == kind && msg.ID == id {
			return msg, true
		}
	}
	return LiveMessage{}, false
}

func liveJob(id, name string) printago.PrintJob {
	return printago.PrintJob{ID: id, PartName: name, Priority: 100}
}

func livePrinter(id, name string, online bool) printago.Printer {
	return printago.Printer{ID: id, Name: name, IsOnline: online}
}

// pauseNextLiveWrite blocks the next writeMsgs before it takes the connection lock.
func pauseNextLiveWrite(t *testing.T, hub *Hub) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	liveBeforeWrite = func() {
		if !paused.CompareAndSwap(false, true) {
			return
		}
		if !hub.mu.TryLock() {
			t.Errorf("Hub.mu held during a socket write")
		} else {
			hub.mu.Unlock()
		}
		close(entered)
		<-releaseCh
	}
	t.Cleanup(func() {
		liveBeforeWrite = nil
		release()
	})
	return entered, release
}

func idleStats(id string) func() map[string]realtime.PrinterStat {
	return func() map[string]realtime.PrinterStat { return map[string]realtime.PrinterStat{id: {State: "IDLE"}} }
}

func TestOpenDuringCoalescedOutage(t *testing.T) {
	store := printago.NewStore(&viewClient{})
	store.Connected(t.Context())
	srv := newSwitchServer(t, store, &stubScheduler{})
	hub := NewHub(srv)
	fx := &liveFixture{hub: hub, srv: newLiveHTTP(t, srv)}
	hub.Refresh(t.Context())
	store.ConnectionLost()
	q := dialLivePageRaw(t, fx, "queue")
	p := dialLivePageRaw(t, fx, "printers")
	for _, frames := range []<-chan string{p, q} {
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":"Connection lost · Automation paused"}`)
	}
	store.Connected(t.Context())
	hub.Refresh(t.Context())
	for _, frames := range []<-chan string{p, q} {
		if got := awaitRawFrames(t, frames); !rawFrameHas(got, `{"type":"data-status","text":""}`) {
			t.Fatalf("missing recovery in %v", got)
		}
	}
}

func TestSharedAutomationHealth(t *testing.T) {
	ctx := t.Context()
	api := &viewClient{}
	store := printago.NewStore(api)
	srv := newSwitchServer(t, store, &stubScheduler{})
	hub := NewHub(srv)
	fx := &liveFixture{hub: hub, srv: newLiveHTTP(t, srv)}
	go hub.Start(ctx)
	checkHTTP := func(text string) {
		assertDataStatus(t, renderQueue(t, srv), text)
		assertPrintersStatus(t, renderPrinters(t, srv), text)
	}
	checkHTTP("Synchronizing data")
	store.Connected(ctx)
	q := dialLivePageRaw(t, fx, "queue")
	p := dialLivePageRaw(t, fx, "printers")
	for _, frames := range []<-chan string{p, q} {
		assertOpeningStatus(t, awaitRawFrames(t, frames), `{"type":"data-status","text":""}`)
	}
	check := func(text string) {
		checkHTTP(text)
		for _, frames := range []<-chan string{p, q} {
			if got := awaitRawFrames(t, frames); !rawFrameHas(got, `{"type":"data-status","text":"`+text+`"}`) {
				t.Fatalf("missing %q in %v", text, got)
			}
		}
	}
	store.ConnectionLost()
	check("Connection lost · Automation paused")
	api.jobsErr = errors.New("unavailable")
	store.ConnectedAfterDrain(ctx, func() { check("Synchronizing data") })
	check("Incomplete data · Automation paused")
	api.jobsErr = nil
	store.ConnectedAfterDrain(ctx, func() { check("Synchronizing data") })
	check("")
}

func TestHubReadsHealthOutsideLock(t *testing.T) {
	server, err := NewServer(&viewClient{}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHub(server)
	server.SetDataStatus(func() string {
		if !h.mu.TryLock() {
			t.Error("hub lock held during health read")
		} else {
			h.mu.Unlock()
		}
		return "Synchronizing data"
	})
	h.Refresh(context.Background())
	client := &liveConn{page: "queue"}
	h.openClient(client)
	if client.dataStatus != "Synchronizing data" {
		t.Fatalf("opening status = %q", client.dataStatus)
	}
}

func TestTelemetryUpdatesOnlyAffectedArticle(t *testing.T) {
	api := richViewClient()
	api.printers[1].IsOnline = true
	store := &trafficStore{Store: printago.NewStore(api)}
	store.Connected(t.Context())
	srv := newSwitchServer(t, store, &stubScheduler{})
	plugs := &fakePlugs{status: "up", states: map[string]string{"switch.alpha_plug": "on"}}
	srv.SetPlugs(plugs)
	stat := realtime.PrinterStat{State: "idle"}
	srv.SetPrinterStats(func() map[string]realtime.PrinterStat { return map[string]realtime.PrinterStat{"p-alpha": stat} })
	h := NewHub(srv)
	h.Refresh(t.Context())
	queue, printers := &liveConn{page: "queue", writing: true}, &liveConn{page: "printers", writing: true}
	h.clients[queue], h.clients[printers] = struct{}{}, struct{}{}
	before, calls := h.view, len(api.callList())
	store.calls = 0
	check := func(want string, badge bool) {
		t.Helper()
		h.refreshTelemetry(t.Context())
		if store.calls != 0 || h.view != before || len(api.callList()) != calls {
			t.Error("telemetry rebuilt queue or requested Printago data")
		}
		n := 0
		if badge {
			n = 1
		}
		if len(queue.pending) != n || badge && (queue.pending[0].Type != "next-printer" || !strings.Contains(queue.pending[0].Text, "13 minutes")) {
			t.Fatalf("queue frames %v", queue.pending)
		}
		if len(printers.pending) != 1+n || printers.pending[0].ID != "p-alpha" || printers.pending[0].Before != "p-zulu" || !strings.Contains(printers.pending[0].HTML, want) || !strings.Contains(h.printers.HTML, printers.pending[0].HTML) {
			t.Fatalf("wanted %s in updated article and snapshot, got %v", want, printers.pending)
		}
		queue.pending, printers.pending = nil, nil
	}
	minutes, percent, temp := 13.0, 22.0, 63.0
	stat = realtime.PrinterStat{State: "printing", PrintMinutesLeft: &minutes, PrintPercent: &percent}
	check("22%", true)
	stat.Heaters = []realtime.Heater{{Kind: "bed", Current: &temp}}
	check("Bed 63", false)
	stat.ChamberLight = "on"
	check(" checked", false)
	plugs.states["switch.alpha_plug"] = "off"
	check(`data-state="off"`, false)
}

func TestTelemetryDuringCollectionRefresh(t *testing.T) {
	api := richViewClient()
	api.printers[1].IsOnline = true
	store := printago.NewStore(api)
	store.Connected(t.Context())
	srv := newSwitchServer(t, store, &stubScheduler{})
	stat := realtime.PrinterStat{State: "idle"}
	srv.SetPrinterStats(func() map[string]realtime.PrinterStat { return map[string]realtime.PrinterStat{"p-alpha": stat} })
	h := NewHub(srv)
	h.Refresh(t.Context())
	// Interleave an update after both views have rendered but before commit.
	updated := false
	srv.SetDataStatus(func() string {
		if !updated {
			updated = true
			minutes, percent := 14.0, 33.0
			stat = realtime.PrinterStat{State: "printing", PrintMinutesLeft: &minutes, PrintPercent: &percent}
			h.refreshTelemetry(t.Context())
		}
		return ""
	})
	api.printers[1].Name = "Renamed"
	store.Connected(t.Context())
	h.Refresh(t.Context())
	opening := &liveConn{page: "printers"}
	h.openClient(opening)
	snap := opening.pending[0]
	if !strings.Contains(snap.HTML, "Renamed") || !strings.Contains(snap.HTML, "33%") || snap.NextPrinter == nil || !strings.Contains(*snap.NextPrinter, "14 minutes") {
		t.Fatal("opening snapshot lost a collection or progress update")
	}
}

func TestHubCoalescesTelemetryAndRoutesStoreChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := richViewClient()
		api.printers[1].IsOnline = true
		store := &trafficStore{Store: printago.NewStore(api)}
		go store.Run(t.Context())
		store.Connected(t.Context())
		srv := newSwitchServer(t, store, &stubScheduler{})
		reads := 0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			reads++
			return nil
		})
		h := NewHub(srv)
		h.Refresh(t.Context())
		store.calls, reads = 0, 0
		for range 100 {
			h.TelemetryChanged()
		}
		go h.Start(t.Context())
		synctest.Wait()
		if reads != 1 || store.calls != 0 {
			t.Fatalf("stat reads %d, collection snapshots %d", reads, store.calls)
		}
		if err := store.Apply("stores/store-1/entities/printers", []byte(`{"action":"UPDATE","entityType":"printers","entities":{"p-alpha":{"id":"p-alpha","name":"Renamed"}}}`)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if store.calls == 0 || !strings.Contains(h.printers.HTML, "Renamed") {
			t.Fatal("printer collection change missed")
		}
	})
}
