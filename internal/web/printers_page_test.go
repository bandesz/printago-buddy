package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/homeassistant"
	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestPrintersPageOrdersByName(t *testing.T) {
	api := &viewClient{printers: []printago.Printer{
		{ID: "a", Name: "Beta"},
		{ID: "b", Name: "alpha"},
	}}
	srv := newViewServer(t, api, nil)
	srv.SetDataStatus(func() string { return "" })

	page := renderPrinters(t, srv)
	assertPrintersChrome(t, page, true)
	assertPrinterOrder(t, page, "printer-b", "printer-a")
	assertPrinterName(t, page, "printer-b", "alpha")
	assertPrinterName(t, page, "printer-a", "Beta")

	t.Run("same name", func(t *testing.T) {
		same := &viewClient{printers: []printago.Printer{
			{ID: "b", Name: "Same"},
			{ID: "a", Name: "Same"},
		}}
		page := newViewServer(t, same, nil)
		page.SetDataStatus(func() string { return "" })
		html := renderPrinters(t, page)
		assertPrinterOrder(t, html, "printer-a", "printer-b")
		assertPrinterName(t, html, "printer-a", "Same")
		assertPrinterName(t, html, "printer-b", "Same")
	})
}

func TestPrintersPageEmpty(t *testing.T) {
	srv := newViewServer(t, &viewClient{}, nil)
	srv.SetDataStatus(func() string { return "" })
	page := renderPrinters(t, srv)
	assertPrintersChrome(t, page, true)
	live := outerElementByID(t, page, "printers-live")
	if !strings.Contains(live, `id="printers-empty"`) || !strings.Contains(live, "No printers.") {
		t.Fatalf("#printers-empty missing:\n%s", live)
	}
	if strings.Contains(page, "<article") || strings.Contains(page, `class="printer"`) {
		t.Fatalf("empty page rendered article.printer:\n%s", page)
	}
}

func TestPrinterPlugIcons(t *testing.T) {
	const (
		printerID = "a01"
		name      = "A01-P1S"
		plugSVG   = `<svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" fill="currentColor"><path d="M5 1.5v3h1.2v3.2a1.8 1.8 0 0 0 1.3 1.73V14h1v-4.57a1.8 1.8 0 0 0 1.3-1.73V4.5H11v-3H9.5v3h-3v-3H5z"/></svg>`
	)
	entity := homeassistant.EntityID(name)

	t.Run("off", func(t *testing.T) {
		plugs := &fakePlugs{status: "up", states: map[string]string{entity: "off"}}
		page := renderPrinters(t, plugServer(t, plugs, printago.Printer{ID: printerID, Name: name, IsOnline: true}))
		article := articleByID(t, page, "printer-"+printerID)
		want := `<form method="POST" action="/printers/power" onsubmit="return confirm('Turn on A01-P1S?')"><input type="hidden" name="id" value="a01"><input type="hidden" name="state" value="on"><button type="submit" id="plug-a01" data-state="off" class="plug-off" aria-label="Turn on A01-P1S">` + plugSVG + `</button></form>`
		assertPlugBeforeReady(t, article, printerID, want)
		assertPlugOutsidePanel(t, article, printerID)
		assertDataHA(t, page, "up")
		assertHAError(t, page)
		assertPlugColors(t, page)
		if plugs.sets != 0 {
			t.Fatalf("Set calls = %d, want 0", plugs.sets)
		}
	})

	t.Run("on while printing", func(t *testing.T) {
		jobID := "job-run"
		plugs := &fakePlugs{status: "up", states: map[string]string{entity: "on"}}
		api := &viewClient{
			printers: []printago.Printer{{
				ID: printerID, Name: name, IsOnline: true, PrintingJobID: &jobID,
			}},
			activeJobs: []printago.PrintJob{{ID: jobID, Status: "printing"}},
		}
		srv := newViewServer(t, api, nil)
		srv.SetDataStatus(func() string { return "" })
		srv.SetPlugs(plugs)
		page := renderPrinters(t, srv)
		article := articleByID(t, page, "printer-"+printerID)
		if !strings.Contains(article, ">Printing<") {
			t.Fatalf("printing badge missing:\n%s", article)
		}
		want := `<form method="POST" action="/printers/power" onsubmit="return confirm('Turn off A01-P1S?')"><input type="hidden" name="id" value="a01"><input type="hidden" name="state" value="off"><button type="submit" id="plug-a01" data-state="on" class="plug-on" aria-label="Turn off A01-P1S">` + plugSVG + `</button></form>`
		assertPlugBeforeReady(t, article, printerID, want)
		button := openTagAtID(t, article, "plug-"+printerID)
		if strings.Contains(button, "disabled") {
			t.Fatalf("#plug-%s = %s, want an enabled button while printing", printerID, button)
		}
		assertDataHA(t, page, "up")
		if plugs.sets != 0 {
			t.Fatalf("Set calls = %d, want 0", plugs.sets)
		}
	})

	t.Run("missing entity", func(t *testing.T) {
		plugs := &fakePlugs{status: "up"}
		page := renderPrinters(t, plugServer(t, plugs, printago.Printer{ID: printerID, Name: name, IsOnline: true}))
		article := articleByID(t, page, "printer-"+printerID)
		want := `<button type="button" id="plug-a01" data-state="unavailable" class="plug-unavailable" disabled aria-label="No plug for A01-P1S">` + plugSVG + `</button>`
		assertPlugBeforeReady(t, article, printerID, want)
		if strings.Contains(article, `action="/printers/power"`) {
			t.Fatalf("unavailable plug is wrapped in a power form:\n%s", article)
		}
		assertDataHA(t, page, "up")
	})

	t.Run("ampersand", func(t *testing.T) {
		const amp = "A&B"
		plugs := &fakePlugs{status: "up", states: map[string]string{homeassistant.EntityID(amp): "off"}}
		page := renderPrinters(t, plugServer(t, plugs, printago.Printer{ID: "ab", Name: amp, IsOnline: true}))
		article := articleByID(t, page, "printer-ab")
		plugAt := strings.Index(article, `id="plug-ab"`)
		readyAt := strings.Index(article, `id="ready-ab"`)
		if plugAt < 0 || readyAt < plugAt {
			t.Fatalf("plug markup missing:\n%s", article)
		}
		markup := article[strings.LastIndex(article[:plugAt], "<"):readyAt]
		if strings.Contains(markup, "A&B") {
			t.Fatalf("raw A&B in plug markup:\n%s", markup)
		}
		if !strings.Contains(markup, "A&amp;B") && !strings.Contains(markup, `\u0026`) {
			t.Fatalf("escaped name missing:\n%s", markup)
		}
	})

	t.Run("connecting", func(t *testing.T) {
		plugs := &fakePlugs{
			status: "connecting",
			states: map[string]string{entity: "on", homeassistant.EntityID("B02-P1S"): "off"},
		}
		page := renderPrinters(t, plugServer(t, plugs,
			printago.Printer{ID: printerID, Name: name, IsOnline: true},
			printago.Printer{ID: "b02", Name: "B02-P1S", IsOnline: true},
		))
		assertEveryPlugUnavailable(t, page, name, "B02-P1S", printerID, "b02")
		assertDataHA(t, page, "connecting")
		assertHAError(t, page)
		if strings.Contains(page, "Home Assistant unreachable") {
			t.Fatal("connecting filled #ha-error")
		}
	})

	t.Run("down", func(t *testing.T) {
		plugs := &fakePlugs{
			status: "down",
			states: map[string]string{entity: "on", homeassistant.EntityID("B02-P1S"): "off"},
		}
		page := renderPrinters(t, plugServer(t, plugs,
			printago.Printer{ID: printerID, Name: name, IsOnline: true},
			printago.Printer{ID: "b02", Name: "B02-P1S", IsOnline: true},
		))
		assertEveryPlugUnavailable(t, page, name, "B02-P1S", printerID, "b02")
		assertDataHA(t, page, "down")
		assertHAError(t, page)
	})

	t.Run("nil plugs", func(t *testing.T) {
		page := renderPrinters(t, plugServer(t, nil, printago.Printer{ID: printerID, Name: name, IsOnline: true}))
		if strings.Contains(page, `id="plug-`) || strings.Contains(page, "data-ha") {
			t.Fatalf("nil plugs rendered plug markup:\n%s", page)
		}
		if !strings.Contains(articleByID(t, page, "printer-"+printerID), `id="ready-`+printerID+`"`) {
			t.Fatalf("#ready-%s missing:\n%s", printerID, page)
		}
		assertHAError(t, page)
		if parsePrintersLive(outerElementByID(t, page, "printers-live")).HA != "" {
			t.Fatal("nil plugs parsed a data-ha value")
		}
	})

	t.Run("empty", func(t *testing.T) {
		for _, status := range []string{"connecting", "up", "down"} {
			t.Run(status, func(t *testing.T) {
				page := renderPrinters(t, plugServer(t, &fakePlugs{status: status}))
				live := outerElementByID(t, page, "printers-live")
				if !strings.Contains(live, `id="printers-empty"`) || !strings.Contains(live, "No printers.") {
					t.Fatalf("#printers-empty missing:\n%s", live)
				}
				if strings.Contains(page, `id="plug-`) {
					t.Fatalf("empty list rendered a plug:\n%s", page)
				}
				assertDataHA(t, page, status)
				assertHAError(t, page)
			})
		}
	})

	t.Run("query error", func(t *testing.T) {
		plugs := &fakePlugs{status: "up", states: map[string]string{entity: "off"}}
		page := renderPrintersURL(t, plugServer(t, plugs, printago.Printer{ID: printerID, Name: name, IsOnline: true}), "/printers?error=nope")
		live := outerElementByID(t, page, "printers-live")
		if !strings.Contains(live, ">nope<") {
			t.Fatalf("query error is outside #printers-live:\n%s", live)
		}
		assertDataHA(t, page, "up")
	})

	t.Run("diff", func(t *testing.T) {
		article := `<article id="printer-a01">same</article>`
		prev := parsePrintersLive(plugLiveHTML("up", "", article))
		next := parsePrintersLive(plugLiveHTML("down", "", article))
		if prev.HA != "up" || next.HA != "down" {
			t.Fatalf("parsed data-ha = %q and %q, want up and down", prev.HA, next.HA)
		}
		msgs := printersDiff(prev, next)
		if len(msgs) != 1 || msgs[0].Type != "snapshot" || msgs[0].HTML != next.HTML {
			t.Fatalf("data-ha change = %+v, want one snapshot", msgs)
		}

		changed := parsePrintersLive(plugLiveHTML("up", "", `<article id="printer-a01">on</article>`))
		msgs = printersDiff(prev, changed)
		if len(msgs) != 1 || msgs[0].Type != "upsert" || msgs[0].ID != printerID || !strings.Contains(msgs[0].HTML, ">on<") {
			t.Fatalf("article change = %+v, want one upsert", msgs)
		}

		banner := parsePrintersLive(plugLiveHTML("up", "boom", article))
		msgs = printersDiff(prev, banner)
		if len(msgs) != 1 || msgs[0].Type != "snapshot" || msgs[0].HTML != banner.HTML {
			t.Fatalf("banner change = %+v, want one snapshot", msgs)
		}
	})
}

func plugServer(t *testing.T, plugs homeassistant.Plugs, printers ...printago.Printer) *Server {
	t.Helper()
	srv := newViewServer(t, &viewClient{printers: printers}, nil)
	srv.SetDataStatus(func() string { return "" })
	srv.SetPlugs(plugs)
	return srv
}

func plugLiveHTML(ha, banner, article string) string {
	var b strings.Builder
	b.WriteString(`<div id="printers-live" data-ha="`)
	b.WriteString(ha)
	b.WriteString(`">`)
	if banner != "" {
		b.WriteString(`<div class="error">`)
		b.WriteString(banner)
		b.WriteString(`</div>`)
	}
	b.WriteString(`<div id="printers">`)
	b.WriteString(article)
	b.WriteString(`</div></div>`)
	return b.String()
}

func assertPlugBeforeReady(t *testing.T, article, id, want string) {
	t.Helper()
	at := strings.Index(article, want)
	if at < 0 {
		t.Fatalf("plug markup missing %s\n%s", want, article)
	}
	plug := strings.Index(article, `id="plug-`+id+`"`)
	ready := strings.Index(article, `id="ready-`+id+`"`)
	if plug < 0 || ready < plug {
		t.Fatalf("#plug-%s is not before #ready-%s:\n%s", id, id, article)
	}
	readyForm := strings.Index(article, `<form method="POST" action="/printers/ready">`)
	if readyForm != at+len(want) {
		t.Fatalf("plug is not immediately before the ready form:\n%s", article)
	}
}

func assertPlugOutsidePanel(t *testing.T, article, id string) {
	t.Helper()
	plug := strings.Index(article, `id="plug-`+id+`"`)
	panel := strings.Index(article, `<template id="panel-`+id+`">`)
	if panel < 0 || plug < 0 || plug > panel {
		t.Fatalf("#plug-%s is inside <template id=\"panel-%s\">:\n%s", id, id, article)
	}
	if svg := strings.Index(article, `<svg width="16"`); svg < 0 || svg > panel {
		t.Fatalf("plug svg is inside the panel template:\n%s", article)
	}
}

func assertEveryPlugUnavailable(t *testing.T, page, nameA, nameB string, ids ...string) {
	t.Helper()
	if strings.Contains(page, `action="/printers/power"`) {
		t.Fatalf("unavailable plugs can submit:\n%s", page)
	}
	for _, id := range ids {
		button := openTagAtID(t, page, "plug-"+id)
		if !strings.Contains(button, `type="button"`) || !strings.Contains(button, `data-state="unavailable"`) || !strings.Contains(button, `class="plug-unavailable"`) || !strings.Contains(button, "disabled") {
			t.Fatalf("#plug-%s = %s, want a disabled unavailable button", id, button)
		}
	}
	if !strings.Contains(page, "No plug for "+nameA) || !strings.Contains(page, "No plug for "+nameB) {
		t.Fatalf("unavailable labels missing:\n%s", page)
	}
}

func assertDataHA(t *testing.T, page, status string) {
	t.Helper()
	live := outerElementByID(t, page, "printers-live")
	openEnd := strings.Index(live, ">")
	if openEnd < 0 || !strings.Contains(live[:openEnd], `data-ha="`+status+`"`) {
		t.Fatalf("#printers-live = %s, want data-ha=%s", live, status)
	}
	if got := parsePrintersLive(live).HA; got != status {
		t.Fatalf("parsed data-ha = %q, want %s", got, status)
	}
}

func assertHAError(t *testing.T, page string) {
	t.Helper()
	const el = `<span id="ha-error" hidden></span>`
	at := strings.Index(page, el)
	status := strings.Index(page, `<span class="page-status">`)
	data := strings.Index(page, `id="data-status"`)
	if at < 0 || status < 0 || data < 0 || status > at || data > at {
		t.Fatalf("#ha-error is not an empty hidden span after #data-status:\n%s", page)
	}
	chunk := page[status:at]
	if strings.Count(chunk, "<span") != strings.Count(chunk, "</span>")+1 {
		t.Fatalf("#ha-error is outside .page-status:\n%s", chunk)
	}
	if strings.Contains(outerElementByID(t, page, "printers-live"), "ha-error") {
		t.Fatal("#ha-error is inside #printers-live")
	}
}

func assertPlugColors(t *testing.T, page string) {
	t.Helper()
	for _, rule := range []string{
		".plug-on { color: #16a34a",
		".plug-off { color: #2563eb",
		".plug-unavailable { color: #94a3b8",
	} {
		if !strings.Contains(page, rule) {
			t.Fatalf("css missing %s", rule)
		}
	}
}

type fakePlugs struct {
	mu     sync.Mutex
	status string
	states map[string]string
	sets   int
	setErr error
	calls  []plugSetCall
}

type plugSetCall struct {
	entityID string
	on       bool
	limit    time.Duration
	limited  bool
}

func (f *fakePlugs) Status() string { return f.status }

func (f *fakePlugs) State(entityID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.states[entityID]
}

func (f *fakePlugs) Set(ctx context.Context, entityID string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets++
	call := plugSetCall{entityID: entityID, on: on}
	if deadline, ok := ctx.Deadline(); ok {
		call.limit = time.Until(deadline)
		call.limited = true
	}
	f.calls = append(f.calls, call)
	if f.setErr != nil {
		return f.setErr
	}
	if f.states == nil {
		f.states = map[string]string{}
	}
	f.states[entityID] = "off"
	if on {
		f.states[entityID] = "on"
	}
	return nil
}

func (f *fakePlugs) setCalls() []plugSetCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]plugSetCall(nil), f.calls...)
}

const (
	powerPrinterName = "A01-P1S"
	powerPlugEntity  = "switch.a01_p1s_plug"
)

func TestPrinterPowerPost(t *testing.T) {
	t.Run("on", func(t *testing.T) {
		plugs := powerPlugs("off")
		api, srv := newPowerServer(t, plugs, powerPrinter())
		assertPlugColour(t, renderPrinters(t, srv), panelJobID, "plug-off", "off")
		assertPrinterPostRefreshes(t, srv, api, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"on"},
		}, true, func(rec *httptest.ResponseRecorder) {
			assertNoContent(t, rec)
		})
		assertPlugSet(t, plugs, powerPlugEntity, true)
		waitHubPlug(t, srv, panelJobID, "plug-on", "on")
	})

	t.Run("off", func(t *testing.T) {
		plugs := powerPlugs("on")
		api, srv := printingPowerServer(t, plugs)
		page := renderPrinters(t, srv)
		article := articleByID(t, page, "printer-"+panelJobID)
		if !strings.Contains(article, ">Printing<") {
			t.Fatalf("printing badge missing:\n%s", article)
		}
		assertPlugColour(t, page, panelJobID, "plug-on", "on")
		assertPrinterPostRefreshes(t, srv, api, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"off"},
		}, true, func(rec *httptest.ResponseRecorder) {
			assertNoContent(t, rec)
		})
		assertPlugSet(t, plugs, powerPlugEntity, false)
		html := waitHubPlug(t, srv, panelJobID, "plug-off", "off")
		if !strings.Contains(html, ">Printing<") {
			t.Fatalf("refreshed printers view lost the Printing badge:\n%s", html)
		}
	})

	t.Run("invalid state", func(t *testing.T) {
		plugs := powerPlugs("off")
		api, srv := newPowerServer(t, plugs, powerPrinter())
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"maybe"},
		}, true, obs)
		assertUnprocessable(t, rec, "invalid power state")
		obs.assertQuiet(t)
		assertNoPlugSet(t, plugs)
	})

	t.Run("invalid id", func(t *testing.T) {
		testRejectedPrinterPost(t, "/printers/power", url.Values{
			"id":    {"nope"},
			"state": {"on"},
		}, "invalid printer id")
	})

	t.Run("unknown printer", func(t *testing.T) {
		plugs := powerPlugs("off")
		api, srv := newPowerServer(t, plugs, powerPrinter())
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/power", url.Values{
			"id":    {"bbbbbbbbbbbbbbbbbbbbbbbb"},
			"state": {"on"},
		}, true, obs)
		assertUnprocessable(t, rec, "Failed to set printer power: printer not found")
		obs.assertQuiet(t)
		assertNoPlugSet(t, plugs)
	})

	t.Run("not configured", func(t *testing.T) {
		api, srv := newPowerServer(t, nil, powerPrinter())
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"on"},
		}, true, obs)
		assertUnprocessable(t, rec, "Home Assistant is not configured")
		obs.assertQuiet(t)
	})

	t.Run("set errors", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			body string
		}{
			{name: "unreachable", err: homeassistant.ErrUnreachable, body: "Home Assistant unreachable"},
			{name: "not found", err: homeassistant.ErrNotFound, body: "Failed to set printer power: plug not found"},
			{name: "unavailable", err: homeassistant.ErrUnavailable, body: "Failed to set printer power: plug unavailable"},
			{name: "busy", err: errors.New("busy"), body: "Failed to set printer power: busy"},
			{name: "nope", err: errors.New("nope"), body: "Failed to set printer power: nope"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				plugs := powerPlugs("off")
				plugs.setErr = tc.err
				api, srv := newPowerServer(t, plugs, powerPrinter())
				before := openTagAtID(t, renderPrinters(t, srv), "plug-"+panelJobID)
				obs := armReadyRefresh(api, srv, false)
				rec := postPrinterAction(t, srv, "/printers/power", url.Values{
					"id":    {panelJobID},
					"state": {"on"},
				}, true, obs)
				assertUnprocessable(t, rec, tc.body)
				obs.assertQuiet(t)
				assertPlugSet(t, plugs, powerPlugEntity, true)
				after := openTagAtID(t, renderPrinters(t, srv), "plug-"+panelJobID)
				if before != after {
					t.Fatalf("plug button changed from %s to %s", before, after)
				}
			})
		}
	})

	t.Run("empty slug", func(t *testing.T) {
		plugs := &fakePlugs{status: "up"}
		api, srv := newPowerServer(t, plugs, printago.Printer{
			ID: panelJobID, Name: "---", IsOnline: true,
		})
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"on"},
		}, true, obs)
		assertUnprocessable(t, rec, "Failed to set printer power: plug not found")
		obs.assertQuiet(t)
		assertNoPlugSet(t, plugs)
	})

	t.Run("full page invalid state", func(t *testing.T) {
		api, srv := newPowerServer(t, nil, powerPrinter())
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/power", url.Values{
			"id":    {panelJobID},
			"state": {"maybe"},
		}, false, obs)
		assertSeeOther(t, rec, "/printers?error=invalid%20power%20state")
		obs.assertQuiet(t)
	})

	t.Run("method", func(t *testing.T) {
		testPrinterPostTransport(t, "/printers/power")
	})
}

func powerPlugs(state string) *fakePlugs {
	return &fakePlugs{status: "up", states: map[string]string{powerPlugEntity: state}}
}

func powerPrinter() printago.Printer {
	return printago.Printer{ID: panelJobID, Name: powerPrinterName, IsOnline: true}
}

func newPowerServer(t *testing.T, plugs homeassistant.Plugs, printers ...printago.Printer) (*viewClient, *Server) {
	t.Helper()
	api := &viewClient{printers: printers}
	srv := newPrintersServer(t, api)
	srv.SetPlugs(plugs)
	return api, srv
}

func printingPowerServer(t *testing.T, plugs *fakePlugs) (*viewClient, *Server) {
	t.Helper()
	jobID := "job-run"
	api, srv := newPowerServer(t, plugs, printago.Printer{
		ID: panelJobID, Name: powerPrinterName, IsOnline: true, PrintingJobID: &jobID,
	})
	api.activeJobs = []printago.PrintJob{{ID: jobID, Status: "printing"}}
	return api, srv
}

func assertPlugColour(t *testing.T, page, id, class, state string) {
	t.Helper()
	button := openTagAtID(t, page, "plug-"+id)
	if !strings.Contains(button, `class="`+class+`"`) || !strings.Contains(button, `data-state="`+state+`"`) {
		t.Fatalf("#plug-%s = %s, want class %s data-state %s", id, button, class, state)
	}
}

func assertPlugSet(t *testing.T, plugs *fakePlugs, entityID string, on bool) {
	t.Helper()
	calls := plugs.setCalls()
	if len(calls) != 1 || calls[0].entityID != entityID || calls[0].on != on {
		t.Fatalf("Set = %+v, want one call entity=%s on=%v", calls, entityID, on)
	}
	assertAboutTenSecondsDuration(t, calls[0].limit, calls[0].limited)
}

func assertNoPlugSet(t *testing.T, plugs *fakePlugs) {
	t.Helper()
	if calls := plugs.setCalls(); len(calls) != 0 {
		t.Fatalf("Set = %+v, want no call", calls)
	}
}

func waitHubPlug(t *testing.T, srv *Server, id, class, state string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var html string
	for {
		srv.hub.mu.Lock()
		if srv.hub.printers != nil {
			html = srv.hub.printers.HTML
		}
		srv.hub.mu.Unlock()
		if button, ok := plugOpenTag(html, id); ok && strings.Contains(button, `class="`+class+`"`) && strings.Contains(button, `data-state="`+state+`"`) {
			return html
		}
		if time.Now().After(deadline) {
			t.Fatalf("refreshed #plug-%s missing class %s data-state %s:\n%s", id, class, state, html)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func plugOpenTag(page, id string) (string, bool) {
	at := exactIDIndex(page, "plug-"+id)
	if at < 0 {
		return "", false
	}
	start := strings.LastIndex(page[:at], "<")
	end := strings.Index(page[at:], ">")
	if start < 0 || end < 0 {
		return "", false
	}
	return page[start : at+end+1], true
}

func TestPrintersPageNextPrinter(t *testing.T) {
	jobID := "job-run"
	printerID := "p1"
	minutes := 12.1

	t.Run("idle printer", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{{ID: "p1", Name: "Alpha", IsOnline: true}}}
		page := renderPrinters(t, newPrintersServer(t, api))
		assertNextPrinter(t, page, "next printer available in\n0 minutes")
		if strings.Contains(outerElementByID(t, page, "printers-live"), `id="next-printer"`) {
			t.Fatalf("badge is inside #printers-live:\n%s", page)
		}
	})

	t.Run("soonest remaining time", func(t *testing.T) {
		api := &viewClient{
			printers: []printago.Printer{
				{ID: "off", Name: "Down", IsOnline: false, PrintingJobID: &jobID},
				{ID: "p1", Name: "Runner", IsOnline: true, PrintingJobID: &jobID},
			},
			activeJobs: []printago.PrintJob{{
				ID: jobID, Status: "printing", AssignedPrinterID: &printerID,
			}},
		}
		srv := newPrintersServer(t, api)
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"off": {PrintJobID: jobID, PrintMinutesLeft: float64Ptr(1), State: "RUNNING"},
				"p1":  {PrintJobID: jobID, PrintMinutesLeft: &minutes, State: "RUNNING"},
			}
		})
		assertNextPrinter(t, renderPrinters(t, srv), "next printer available in\n13 minutes")
	})

	t.Run("failed job", func(t *testing.T) {
		api := &viewClient{
			printers: []printago.Printer{{ID: "p1", Name: "Alpha", IsOnline: true, PrintingJobID: &jobID}},
			activeJobs: []printago.PrintJob{{
				ID: jobID, Status: "failed", AssignedPrinterID: &printerID,
			}},
		}
		assertNextPrinter(t, renderPrinters(t, newPrintersServer(t, api)), "next printer available in\n0 minutes")
	})

	t.Run("turned off only", func(t *testing.T) {
		api := &viewClient{printers: []printago.Printer{{ID: "off", Name: "Down", IsOnline: false}}}
		assertNextPrinter(t, renderPrinters(t, newPrintersServer(t, api)), "")
	})

	t.Run("printer load error", func(t *testing.T) {
		api := &viewClient{printersErr: errors.New("disk full")}
		assertNextPrinter(t, renderPrinters(t, newPrintersServer(t, api)), "")
	})
}

func assertNextPrinter(t *testing.T, pageHTML, text string) {
	t.Helper()
	nav := navSection(t, pageHTML)
	want := `<div id="next-printer">` + text + `</div>`
	if !strings.Contains(nav, want) {
		t.Fatalf("nav missing %s:\n%s", want, nav)
	}
	if !strings.Contains(nav, "Printago Buddy") || strings.Index(nav, "Printago Buddy") > strings.Index(nav, `id="next-printer"`) {
		t.Fatalf("badge is not under the Printago Buddy title:\n%s", nav)
	}
}

func TestPrintersPageDataStatusStale(t *testing.T) {
	api := &viewClient{printers: []printago.Printer{{ID: "alpha", Name: "Alpha", IsOnline: true}}}
	cs := newCountedStore(t, api)
	srv := newViewServer(t, api, nil)
	srv.SetDataStatus(cs.store.DataStatusText)

	fresh := renderPrinters(t, srv)
	assertPrintersStatus(t, fresh, "")
	assertPrinterName(t, fresh, "printer-alpha", "Alpha")

	cs.staleFromActiveClock(t)
	stale := renderPrinters(t, srv)
	assertPrintersStatus(t, stale, "Data is stale")
	assertPrinterName(t, stale, "printer-alpha", "Alpha")
}

func TestPrintersPagePrinterLoadError(t *testing.T) {
	api := &viewClient{printersErr: errors.New("disk full")}
	srv := newViewServer(t, api, nil)
	srv.SetDataStatus(func() string { return "" })
	page := renderPrinters(t, srv)
	assertPrintersChrome(t, page, true)
	assertBannerTexts(t, page, "Failed to load printers: disk full")
	live := outerElementByID(t, page, "printers-live")
	if !strings.Contains(live, "Failed to load printers: disk full") {
		t.Fatalf("banner is outside #printers-live:\n%s", page)
	}
	if strings.Contains(page, "<article") || strings.Contains(page, `class="printer"`) {
		t.Fatalf("load error rendered article.printer:\n%s", page)
	}
	if calls := api.callList(); len(calls) != 1 || calls[0] != "get-printers" {
		t.Fatalf("calls = %v, want only get-printers", calls)
	}
}

func TestPrintersPageJobLoadError(t *testing.T) {
	const (
		activeURI  = "https://cdn.example/active-should-hide.png"
		pendingURI = "https://cdn.example/pending-should-hide.png"
	)
	client := func() *viewClient {
		offJob := "job-off"
		runJob := "job-run"
		empty := ""
		partID := "part-next"
		api := newAssignedClient(
			printago.Printer{ID: "p-off", Name: "Down", IsOnline: false, PrintingJobID: &offJob},
			printago.Printer{ID: "p-idle", Name: "Idle", IsOnline: true, PrintingJobID: &empty, ConfirmedReady: true},
			printago.Printer{ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob, ConfirmedReady: true},
		)
		api.activeJobs = []printago.PrintJob{{
			ID:                runJob,
			Status:            "printing",
			PartID:            &partID,
			BuildThumbnailURI: uriPtr(activeURI),
		}}
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", pendingURI, "")}
		return api
	}
	pendingCalls := []string{"get-printers", "get-slots", "get-materials", "get-variants", "get-jobs"}
	activeCalls := append(append([]string{}, pendingCalls...), "get-active-jobs")

	t.Run("pending", func(t *testing.T) {
		api := client()
		api.jobsErr = errors.New("disk full")
		page := renderPrinters(t, newPrintersServer(t, api))
		assertDegradedJobPage(t, page)
		if strings.Contains(page, activeURI) || strings.Contains(page, pendingURI) {
			t.Fatalf("pending-job error used a job thumbnail:\n%s", page)
		}
		assertViewCalls(t, api, pendingCalls...)
	})

	t.Run("active", func(t *testing.T) {
		api := client()
		api.activeJobsErr = errors.New("disk full")
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
			matchedGroup("job-pending", "p-idle"),
		}}
		page := renderPrinters(t, newDisabledPlanServer(t, api))
		assertDegradedJobPage(t, page)
		if strings.Contains(page, activeURI) || strings.Contains(page, pendingURI) {
			t.Fatalf("active-job error used a job thumbnail:\n%s", page)
		}
		assertViewCalls(t, api, activeCalls...)
	})

	for _, tc := range []struct {
		name string
		set  func(*viewClient)
	}{
		{name: "previous pending", set: func(api *viewClient) { api.jobsErr = errors.New("disk full") }},
		{name: "previous active", set: func(api *viewClient) { api.activeJobsErr = errors.New("disk full") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := client()
			srv := newPrintersServer(t, api)
			first := renderPrinters(t, srv)
			running := articleByID(t, first, "printer-p-run")
			idle := articleByID(t, first, "printer-p-idle")
			offline := articleByID(t, first, "printer-p-off")
			if !strings.Contains(running, activeURI) || strings.Contains(idle, pendingURI) {
				t.Fatalf("first view = running %s idle %s, want the active thumbnail only", running, idle)
			}
			for i := range api.printers {
				if api.printers[i].ID == "p-run" {
					api.printers[i].Name = "Renamed"
				}
			}
			tc.set(api)
			second := renderPrinters(t, srv)
			assertBannerTexts(t, second, "Failed to load print jobs: disk full")
			if articleByID(t, second, "printer-p-run") != running ||
				articleByID(t, second, "printer-p-idle") != idle ||
				articleByID(t, second, "printer-p-off") != offline {
				t.Fatalf("getter error replaced the previous articles:\n%s", second)
			}
			if strings.Contains(second, "Renamed") {
				t.Fatalf("getter error rebuilt printers:\n%s", second)
			}
		})
	}

	t.Run("empty previous", func(t *testing.T) {
		api := &viewClient{}
		srv := newPrintersServer(t, api)
		page := renderPrinters(t, srv)
		if strings.Contains(page, "<article") {
			t.Fatalf("empty view rendered an article:\n%s", page)
		}
		runJob := "job-run"
		api.printers = []printago.Printer{{
			ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob,
		}}
		api.jobsErr = errors.New("disk full")
		page = renderPrinters(t, srv)
		assertBannerTexts(t, page, "Failed to load print jobs: disk full")
		if strings.Contains(page, "<article") || strings.Contains(page, "Runner") {
			t.Fatalf("empty view invented articles:\n%s", page)
		}
	})
}

func TestPrintersPageCatalogLoadError(t *testing.T) {
	cases := []struct {
		name   string
		banner string
		calls  []string
		set    func(*viewClient)
	}{
		{
			name:   "slots",
			banner: "Failed to load printer slots: disk full",
			calls:  []string{"get-printers", "get-slots"},
			set:    func(api *viewClient) { api.slotsErr = errors.New("disk full") },
		},
		{
			name:   "materials",
			banner: "Failed to load materials: disk full",
			calls:  []string{"get-printers", "get-slots", "get-materials"},
			set:    func(api *viewClient) { api.materialsErr = errors.New("disk full") },
		},
		{
			name:   "variants",
			banner: "Failed to load material variants: disk full",
			calls:  []string{"get-printers", "get-slots", "get-materials", "get-variants"},
			set:    func(api *viewClient) { api.variantsErr = errors.New("disk full") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newAssignedClient(readyPrinter("p-a", "Alpha", true))
			tc.set(api)
			page := renderPrinters(t, newPrintersServer(t, api))
			assertCatalogBanner(t, page, tc.banner)
			assertViewCalls(t, api, tc.calls...)
		})

		t.Run(tc.name+" keeps previous", func(t *testing.T) {
			api := newAssignedClient(readyPrinter("p-a", "Alpha", true))
			srv := newPrintersServer(t, api)
			first := renderPrinters(t, srv)
			article := articleByID(t, first, "printer-p-a")
			if strings.Contains(first, `class="error"`) {
				t.Fatalf("first view had a banner:\n%s", first)
			}
			api.printers[0].Name = "Beta"
			before := len(api.callList())
			tc.set(api)
			second := renderPrinters(t, srv)
			assertBannerTexts(t, second, tc.banner)
			if articleByID(t, second, "printer-p-a") != article {
				t.Fatalf("getter error replaced the previous article:\n%s", second)
			}
			if strings.Contains(second, "Beta") {
				t.Fatalf("getter error rebuilt the printer:\n%s", second)
			}
			if got := api.callList()[before:]; !slices.Equal(got, tc.calls) {
				t.Fatalf("calls = %v, want %v", got, tc.calls)
			}
		})
	}

	t.Run("printer error keeps previous", func(t *testing.T) {
		const keptURI = "https://cdn.example/kept.png"
		api := newRunningClient(runningJob("printing", keptURI, ""), nil)
		srv := newPrintersServer(t, api)
		page := renderPrinters(t, srv)
		article := articleByID(t, page, "printer-p-run")
		if !strings.Contains(article, keptURI) {
			t.Fatalf("first view dropped the thumbnail:\n%s", page)
		}
		api.printers[0].Name = "Renamed"
		api.printersErr = errors.New("disk full")
		page = renderPrinters(t, srv)
		assertBannerTexts(t, page, "Failed to load printers: disk full")
		if articleByID(t, page, "printer-p-run") != article {
			t.Fatalf("printer error replaced the previous article:\n%s", page)
		}
		if strings.Contains(page, "Renamed") {
			t.Fatalf("printer error rebuilt the printer:\n%s", page)
		}
		api.printersErr = nil
		api.slotsErr = errors.New("disk full")
		page = renderPrinters(t, srv)
		assertBannerTexts(t, page, "Failed to load printer slots: disk full")
		if articleByID(t, page, "printer-p-run") != article || !strings.Contains(page, keptURI) {
			t.Fatalf("slots error after a printer error dropped the previous article:\n%s", page)
		}
	})

	t.Run("empty view invents nothing", func(t *testing.T) {
		api := &viewClient{}
		srv := newPrintersServer(t, api)
		page := renderPrinters(t, srv)
		if strings.Contains(page, "<article") {
			t.Fatalf("empty view rendered an article:\n%s", page)
		}
		api.printers = []printago.Printer{{ID: "p-a", Name: "Alpha", IsOnline: true}}
		api.slotsErr = errors.New("disk full")
		page = renderPrinters(t, srv)
		assertCatalogBanner(t, page, "Failed to load printer slots: disk full")
		if strings.Contains(page, "<article") || strings.Contains(page, "Alpha") {
			t.Fatalf("empty view invented articles:\n%s", page)
		}
	})
}

func TestPrintersPageMatchError(t *testing.T) {
	const (
		buildURI   = "https://cdn.example/running.png"
		pendingURI = "https://cdn.example/pending-match.png"
		runID      = "p-run"
		idleID     = "p-idle"
	)
	client := func() *viewClient {
		jobID := "job-run"
		partID := "part-next"
		api := newAssignedClient(
			readyPrinter(idleID, "Idle", true),
			printago.Printer{ID: runID, Name: "Runner", IsOnline: true, PrintingJobID: &jobID},
		)
		api.activeJobs = []printago.PrintJob{{
			ID:                jobID,
			Status:            "printing",
			PartID:            &partID,
			BuildThumbnailURI: uriPtr(buildURI),
		}}
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", pendingURI, "")}
		return api
	}
	assertMatchBlocks := func(t *testing.T, page, banner string) {
		t.Helper()
		assertBannerTexts(t, page, banner)
		live := outerElementByID(t, page, "printers-live")
		if !strings.Contains(live, banner) {
			t.Fatalf("banner is outside #printers-live:\n%s", page)
		}
		running := assertRunningBlock(t, page, runID)
		assertJobThumbnail(t, running, buildURI, "")
		assertFilamentChip(t, running)
		idle := assertStatusBlock(t, page, idleID, "unmatched", "#ea580c")
		assertNoJobPreview(t, idle)
		if strings.Contains(page, pendingURI) {
			t.Fatalf("match error showed the pending job:\n%s", page)
		}
	}

	t.Run("group matching", func(t *testing.T) {
		api := client()
		api.groupErr = errors.New("matcher down")
		srv := newDisabledPlanServer(t, api)
		page := renderPrinters(t, srv)
		assertMatchBlocks(t, page, "Failed to match print jobs: matcher down")
		assertGroupCalls(t, api, []string{"job-pending"})
		again := renderPrinters(t, srv)
		if outerElementByID(t, again, "printers-live") != outerElementByID(t, page, "printers-live") {
			t.Fatalf("second view changed the banner or blocks:\n%s", again)
		}
		assertGroupCalls(t, api, []string{"job-pending"})
	})

	t.Run("troubleshoot", func(t *testing.T) {
		api := client()
		api.groupResult = tagsMatchGroup("job-pending", idleID)
		api.troubleErr = errors.New("trouble down")
		srv := newDisabledPlanServer(t, api)
		page := renderPrinters(t, srv)
		assertMatchBlocks(t, page, "Failed to match print jobs: trouble down")
		assertGroupCalls(t, api, []string{"job-pending"})
		assertTroubleshootCalls(t, api, "job-pending")
		again := renderPrinters(t, srv)
		if outerElementByID(t, again, "printers-live") != outerElementByID(t, page, "printers-live") {
			t.Fatalf("second view changed the banner or blocks:\n%s", again)
		}
		assertGroupCalls(t, api, []string{"job-pending"})
		assertTroubleshootCalls(t, api, "job-pending")
	})

	t.Run("truncated page", func(t *testing.T) {
		api := client()
		api.groupScript = []printago.GroupMatchingResult{
			{Truncated: true},
			{
				Truncated: true,
				Groups: []printago.MatchGroup{
					matchedGroup("job-pending", idleID),
				},
			},
		}
		srv := newDisabledPlanServer(t, api)
		page := renderPrinters(t, srv)
		assertMatchBlocks(t, page, "Failed to match print jobs: group matching truncated")
		assertGroupCalls(t, api, []string{"job-pending"}, []string{"job-pending"})
		again := renderPrinters(t, srv)
		if outerElementByID(t, again, "printers-live") != outerElementByID(t, page, "printers-live") {
			t.Fatalf("second view changed the banner or blocks:\n%s", again)
		}
		assertGroupCalls(t, api, []string{"job-pending"}, []string{"job-pending"})
	})
}

func assertDegradedJobPage(t *testing.T, page string) {
	t.Helper()
	assertBannerTexts(t, page, "Failed to load print jobs: disk full")
	live := outerElementByID(t, page, "printers-live")
	if !strings.Contains(live, "Failed to load print jobs: disk full") {
		t.Fatalf("banner is outside #printers-live:\n%s", page)
	}
	if strings.Count(page, "<article") != 3 {
		t.Fatalf("article count = %d, want one per printer:\n%s", strings.Count(page, "<article"), page)
	}
	assertPrinterOrder(t, page, "printer-p-off", "printer-p-idle", "printer-p-run")
	offline := assertStatusBlock(t, page, "p-off", "offline", "#94a3b8")
	assertNoJobPreview(t, offline)
	idle := assertStatusBlock(t, page, "p-idle", "unmatched", "#ea580c")
	assertNoJobPreview(t, idle)
	running := assertRunningBlock(t, page, "p-run")
	if strings.Contains(running, "job-thumbnail") || strings.Contains(running, "<img") || strings.Contains(running, `class="material-list"`) {
		t.Fatalf("running block showed a thumbnail or filaments:\n%s", running)
	}
	assertNoProgress(t, running)
}

func assertCatalogBanner(t *testing.T, page, banner string) {
	t.Helper()
	assertBannerTexts(t, page, banner)
	live := outerElementByID(t, page, "printers-live")
	if !strings.Contains(live, banner) {
		t.Fatalf("banner is outside #printers-live:\n%s", page)
	}
	if strings.Contains(page, "<article") || strings.Contains(page, `class="printer"`) {
		t.Fatalf("load error rendered article.printer:\n%s", page)
	}
}

func TestPrintersPageRunningJob(t *testing.T) {
	const (
		printerID = "p-run"
		buildURI  = "https://cdn.example/build.png"
		partURI   = "https://cdn.example/part.png"
	)

	t.Run("printing", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, partURI), &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		if !strings.Contains(article, `<img class="job-thumbnail" src="`+buildURI+`"`) {
			t.Fatalf("thumbnail src = %s, want %s", article, buildURI)
		}
		if strings.Contains(article, partURI) {
			t.Fatalf("thumbnail used thumbnailUri while buildThumbnailUri is set:\n%s", article)
		}
		assertFilamentChip(t, article)
		assertClassText(t, article, "progress", "43%")
		assertClassText(t, article, "time-left", "1h 12m")
		assertCachedTelemetry(t, api)
	})

	t.Run("thumbnail uri", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", "", partURI), &printago.PrintTelemetry{
			Percent: float64Ptr(1),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		if !strings.Contains(article, `<img class="job-thumbnail" src="`+partURI+`"`) {
			t.Fatalf("thumbnail src = %s, want %s", article, partURI)
		}
		assertCachedTelemetry(t, api)
	})

	t.Run("null time remaining", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), &printago.PrintTelemetry{
			Percent: float64Ptr(10.2),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		assertClassText(t, article, "progress", "10%")
		if strings.Contains(article, `class="time-left"`) {
			t.Fatalf("null timeRemaining rendered .time-left:\n%s", article)
		}
		assertCachedTelemetry(t, api)
	})

	t.Run("missing sample", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), nil)
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		assertNoProgress(t, article)
		assertNoTelemetryBanner(t, page)
		if !strings.Contains(article, `<img class="job-thumbnail" src="`+buildURI+`"`) {
			t.Fatalf("missing sample dropped the thumbnail:\n%s", article)
		}
		assertFilamentChip(t, article)
		assertCachedTelemetry(t, api)
	})

	t.Run("null percent", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), &printago.PrintTelemetry{
			TimeRemaining: float64Ptr(90),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		assertNoProgress(t, article)
		assertNoTelemetryBanner(t, page)
		if !strings.Contains(article, `<img class="job-thumbnail" src="`+buildURI+`"`) {
			t.Fatalf("null percent dropped the thumbnail:\n%s", article)
		}
		assertCachedTelemetry(t, api)
	})

	t.Run("empty preview", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", "", ""), &printago.PrintTelemetry{
			Percent: float64Ptr(42.5),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		if !strings.Contains(article, `class="job-thumbnail-placeholder"`) {
			t.Fatalf("empty preview missing placeholder:\n%s", article)
		}
		if strings.Contains(article, "<img") {
			t.Fatalf("empty preview rendered img.job-thumbnail:\n%s", article)
		}
		assertCachedTelemetry(t, api)
	})

	t.Run("paused", func(t *testing.T) {
		api := newRunningClient(runningJob("paused", buildURI, ""), &printago.PrintTelemetry{
			Percent: float64Ptr(42.5),
			Event:   &printago.TelemetryEvent{Severity: "info", Message: "heating"},
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		assertRunningBlock(t, page, printerID)
		assertCachedTelemetry(t, api)
	})

	t.Run("printer stats", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), nil)
		srv := newPrintersServer(t, api)
		percent := 8.0
		minutes := 118.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				printerID: {
					PrintPercent:     &percent,
					PrintMinutesLeft: &minutes,
					PrintJobID:       "job-run",
				},
			}
		})
		page := renderPrinters(t, srv)
		article := assertRunningBlock(t, page, printerID)
		assertClassText(t, article, "progress", "8%")
		assertClassText(t, article, "time-left", "1h 58m")
		assertNoTelemetryBanner(t, page)
	})

	t.Run("printer stats other job", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
		})
		srv := newPrintersServer(t, api)
		percent := 8.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				printerID: {PrintPercent: &percent, PrintJobID: "other-job"},
			}
		})
		page := renderPrinters(t, srv)
		article := assertRunningBlock(t, page, printerID)
		assertClassText(t, article, "progress", "43%")
		assertClassText(t, article, "time-left", "1h 12m")
	})

	t.Run("sending-to-printer", func(t *testing.T) {
		api := newRunningClient(runningJob("sending-to-printer", buildURI, ""), &printago.PrintTelemetry{
			Percent: float64Ptr(0),
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		assertClassText(t, article, "progress", "0%")
		assertCachedTelemetry(t, api)
	})
}

func TestPrintersPageSmartQueueAssignment(t *testing.T) {
	const (
		yesID   = "p-yes"
		noID    = "p-no"
		yesURI  = "https://cdn.example/yes-build.png"
		noURI   = "https://cdn.example/no-build.png"
		yesPart = "https://cdn.example/yes-part.png"
		noPart  = "https://cdn.example/no-part.png"
	)
	api := newAssignedClient(
		readyPrinter(yesID, "Ready Yes", true),
		readyPrinter(noID, "Ready No", false),
	)
	api.jobs = []printago.PrintJob{
		pendingPreviewJob("job-yes", yesURI, yesPart),
		pendingPreviewJob("job-no", noURI, noPart),
	}
	plan := assignedPlan(
		row("job-yes", yesID),
		row("job-no", noID),
	)

	page := renderPrinters(t, newPrintersPlanServer(t, api, plan))
	if strings.Contains(page, `class="error"`) {
		t.Fatalf("empty plan error rendered a banner:\n%s", page)
	}
	yes := assertStatusBlock(t, page, yesID, "ready", "#16a34a")
	no := assertStatusBlock(t, page, noID, "ready", "#16a34a")
	assertJobThumbnail(t, yes, yesURI, yesPart)
	assertJobThumbnail(t, no, noURI, noPart)
	assertFilamentChip(t, yes)
	assertFilamentChip(t, no)
	assertReadyToggle(t, yes, yesID, true)
	assertReadyToggle(t, no, noID, false)
	assertNoGroupMatching(t, api)

	t.Run("plan error", func(t *testing.T) {
		client := newAssignedClient(readyPrinter(yesID, "Ready Yes", true))
		client.jobs = []printago.PrintJob{pendingPreviewJob("job-yes", yesURI, yesPart)}
		broken := assignedPlan(row("job-yes", yesID))
		broken.Err = "plan broke"
		page := renderPrinters(t, newPrintersPlanServer(t, client, broken))
		assertBannerTexts(t, page, "plan broke")
		live := outerElementByID(t, page, "printers-live")
		if !strings.Contains(live, "plan broke") {
			t.Fatalf("plan error is outside #printers-live:\n%s", page)
		}
		article := assertStatusBlock(t, page, yesID, "ready", "#16a34a")
		assertJobThumbnail(t, article, yesURI, yesPart)
		assertFilamentChip(t, article)
		assertNoGroupMatching(t, client)
	})
}

func TestPrintersPageUnmatched(t *testing.T) {
	const (
		printerID = "p-idle"
		uri       = "https://cdn.example/unassigned.png"
	)
	api := newAssignedClient(readyPrinter(printerID, "Idle", true))
	api.jobs = []printago.PrintJob{pendingPreviewJob("job-other", uri, "")}
	plan := assignedPlan(row("job-other", "p-other"))

	page := renderPrinters(t, newPrintersPlanServer(t, api, plan))
	article := assertStatusBlock(t, page, printerID, "unmatched", "#ea580c")
	assertPrinterName(t, page, "printer-"+printerID, "Idle")
	assertReadyToggle(t, article, printerID, true)
	assertNoJobPreview(t, article)
	if strings.Contains(article, uri) {
		t.Fatalf("unmatched block showed the unassigned job:\n%s", article)
	}
	assertNoGroupMatching(t, api)
}

func TestPrintersPageOffline(t *testing.T) {
	const (
		printerID = "p-off"
		activeURI = "https://cdn.example/printing.png"
		nextURI   = "https://cdn.example/offline-next.png"
	)
	jobID := "job-printing"
	api := newAssignedClient(printago.Printer{
		ID:             printerID,
		Name:           "Down",
		IsOnline:       false,
		ConfirmedReady: true,
		PrintingJobID:  &jobID,
	})
	api.activeJobs = []printago.PrintJob{{
		ID:                jobID,
		Status:            "printing",
		BuildThumbnailURI: uriPtr(activeURI),
	}}
	api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", nextURI, "")}
	plan := assignedPlan(row("job-pending", printerID))

	page := renderPrinters(t, newPrintersPlanServer(t, api, plan))
	article := assertStatusBlock(t, page, printerID, "offline", "#94a3b8")
	assertPrinterName(t, page, "printer-"+printerID, "Down")
	assertReadyToggle(t, article, printerID, true)
	assertNoJobPreview(t, article)
	if strings.Contains(article, activeURI) || strings.Contains(article, nextURI) {
		t.Fatalf("offline block showed a job thumbnail:\n%s", article)
	}
	assertNoGroupMatching(t, api)
}

func TestPrintersPageBadge(t *testing.T) {
	const buildURI = "https://cdn.example/badge.png"

	t.Run("printing", func(t *testing.T) {
		api := newRunningClient(runningJob("printing", buildURI, ""), nil)
		page := renderPrinters(t, newPrintersServer(t, api))
		assertPrinterBadge(t, page, "p-run", "Runner", "Printing", "running")
	})

	t.Run("paused", func(t *testing.T) {
		api := newRunningClient(runningJob("paused", buildURI, ""), nil)
		page := renderPrinters(t, newPrintersServer(t, api))
		assertPrinterBadge(t, page, "p-run", "Runner", "Paused", "running")
	})

	t.Run("sending", func(t *testing.T) {
		api := newRunningClient(runningJob("sending-to-printer", buildURI, ""), nil)
		page := renderPrinters(t, newPrintersServer(t, api))
		assertPrinterBadge(t, page, "p-run", "Runner", "Sending", "running")
	})

	t.Run("ready", func(t *testing.T) {
		const id = "p-yes"
		api := newAssignedClient(readyPrinter(id, "Ready Yes", true))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-yes", buildURI, "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-yes", id))))
		assertPrinterBadge(t, page, id, "Ready Yes", "Ready", "ready")
		assertNextLabel(t, articleByID(t, page, "printer-"+id), false)
	})

	t.Run("waiting", func(t *testing.T) {
		const id = "p-wait"
		api := newAssignedClient(readyPrinter(id, "Wait", false))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-wait", buildURI, "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-wait", id))))
		assertPrinterBadge(t, page, id, "Wait", "Waiting", "ready")
		article := articleByID(t, page, "printer-"+id)
		assertNextLabel(t, article, true)
		assertNextLabel(t, panelTemplate(t, page, id), true)
		rule := cssRule(t, page, ".next-label {")
		for _, want := range []string{"position: absolute", "top: 6px", "left: 6px"} {
			if !strings.Contains(rule, want) {
				t.Fatalf(".next-label = %s, want %s", rule, want)
			}
		}
	})

	t.Run("unmatched", func(t *testing.T) {
		const id = "p-idle"
		api := newAssignedClient(readyPrinter(id, "Idle", false))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-other", buildURI, "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-other", "p-other"))))
		assertPrinterBadge(t, page, id, "Idle", "Unmatched", "unmatched")
	})

	t.Run("offline", func(t *testing.T) {
		const id = "p-off"
		jobID := "job-printing"
		api := newAssignedClient(printago.Printer{
			ID:             id,
			Name:           "Down",
			IsOnline:       false,
			ConfirmedReady: true,
			PrintingJobID:  &jobID,
		})
		api.activeJobs = []printago.PrintJob{{
			ID:     jobID,
			Status: "printing",
		}}
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", buildURI, "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-pending", id))))
		assertPrinterBadge(t, page, id, "Down", "Offline", "offline")
	})

	t.Run("error", func(t *testing.T) {
		job := runningJob("paused", buildURI, "")
		api := newRunningClient(job, &printago.PrintTelemetry{
			Event: &printago.TelemetryEvent{Severity: "error", Message: "nozzle clog"},
		})
		page := renderPrinters(t, newPrintersServer(t, api))
		assertPrinterBadge(t, page, "p-run", "Runner", "Error", "error")
	})

	t.Run("degraded running", func(t *testing.T) {
		runJob := "job-run"
		api := newAssignedClient(
			printago.Printer{ID: "p-off", Name: "Down", IsOnline: false},
			printago.Printer{ID: "p-idle", Name: "Idle", IsOnline: true},
			printago.Printer{ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob},
		)
		api.jobsErr = errors.New("disk full")
		page := renderPrinters(t, newPrintersServer(t, api))
		assertPrinterBadge(t, page, "p-run", "Runner", "Running", "running")
		assertPrinterBadge(t, page, "p-off", "Down", "Offline", "offline")
		assertPrinterBadge(t, page, "p-idle", "Idle", "Unmatched", "unmatched")
		running := articleByID(t, page, "printer-p-run")
		if strings.Contains(running, "job-thumbnail") || strings.Contains(running, "Printing") {
			t.Fatalf("degraded running card showed a job word or thumbnail:\n%s", running)
		}
	})
}

func TestPrintersPageLocalPrint(t *testing.T) {
	const id = "p-local"
	const buildURI = "https://cdn.example/next.png"

	t.Run("running", func(t *testing.T) {
		api := newAssignedClient(readyPrinter(id, "Bench", false))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-next", buildURI, "")}
		srv := newPrintersPlanServer(t, api, assignedPlan(row("job-next", id)))
		percent := 35.0
		minutes := 163.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {State: "RUNNING", TaskName: "Bottom_plate_2", PrintPercent: &percent, PrintMinutesLeft: &minutes},
			}
		})
		page := renderPrinters(t, srv)
		assertPrinterBadge(t, page, id, "Bench", "Printing", "running")
		article := articleByID(t, page, "printer-"+id)
		if strings.Contains(article, buildURI) {
			t.Fatalf("local print showed the next Printago job:\n%s", article)
		}
		assertLocalPrintName(t, article, "Bottom_plate_2")
		if !strings.Contains(article, "35%") || !strings.Contains(article, "2h 43m") {
			t.Fatalf("progress missing:\n%s", article)
		}
		assertIdlePrinterCommands(t, page, id, true, false, true, false)
		frag := panelTemplate(t, page, id)
		assertPanelHeading(t, frag, "Bench", "Printing")
		assertPanelJob(t, frag, "Bottom_plate_2", "", false)
	})

	t.Run("paused", func(t *testing.T) {
		api := newAssignedClient(readyPrinter(id, "Bench", false))
		srv := newPrintersServer(t, api)
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {State: "PAUSE", TaskName: "base3_plate_2"},
			}
		})
		page := renderPrinters(t, srv)
		assertPrinterBadge(t, page, id, "Bench", "Paused", "running")
		assertLocalPrintName(t, articleByID(t, page, "printer-"+id), "base3_plate_2")
		assertIdlePrinterCommands(t, page, id, false, true, true, false)
		frag := panelTemplate(t, page, id)
		assertPanelJob(t, frag, "base3_plate_2", "", false)
	})

	t.Run("unnamed", func(t *testing.T) {
		api := newAssignedClient(readyPrinter(id, "Bench", true))
		srv := newPrintersServer(t, api)
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {State: "printing"},
			}
		})
		page := renderPrinters(t, srv)
		assertPrinterBadge(t, page, id, "Bench", "Printing", "running")
		assertLocalPrintName(t, articleByID(t, page, "printer-"+id), "Local print")
		frag := panelTemplate(t, page, id)
		assertPanelJob(t, frag, "Local print", "", false)
	})

	t.Run("finish stays idle", func(t *testing.T) {
		api := newAssignedClient(readyPrinter(id, "Bench", false))
		srv := newPrintersServer(t, api)
		percent := 100.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {State: "FINISH", TaskName: "base1", PrintPercent: &percent},
			}
		})
		page := renderPrinters(t, srv)
		assertPrinterBadge(t, page, id, "Bench", "Unmatched", "unmatched")
		article := articleByID(t, page, "printer-"+id)
		if strings.Contains(article, "base1") || strings.Contains(article, "100%") {
			t.Fatalf("finished local print still rendered:\n%s", article)
		}
	})

	t.Run("printago job wins", func(t *testing.T) {
		job := runningJob("printing", buildURI, "")
		job.PartName = "Widget"
		api := newRunningClient(job, nil)
		srv := newPrintersServer(t, api)
		percent := 35.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p-run": {State: "RUNNING", TaskName: "Bottom_plate_2", PrintPercent: &percent},
			}
		})
		page := renderPrinters(t, srv)
		assertPrinterBadge(t, page, "p-run", "Runner", "Printing", "running")
		frag := panelTemplate(t, page, "p-run")
		assertPanelJob(t, frag, "Widget", buildURI, true)
		if strings.Contains(frag, "Bottom_plate_2") || strings.Contains(frag, "35%") {
			t.Fatalf("printer stat replaced the Printago job:\n%s", frag)
		}
		assertCurrentJobCommands(t, page, "p-run", "job-run", true, false, false)
	})
}

func TestPrintersPagePanel(t *testing.T) {
	const (
		buildURI = "https://cdn.example/panel-build.png"
		partURI  = "https://cdn.example/panel-part.png"
	)

	t.Run("shell", func(t *testing.T) {
		page := renderPrinters(t, newPrintersServer(t, &viewClient{}))
		assertPanelShell(t, page)
	})

	t.Run("printing", func(t *testing.T) {
		job := runningJob("printing", buildURI, partURI)
		job.PartName = "Widget"
		job.Label = "Plate 1"
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
		})
		srv := newPrintersServer(t, api)
		current := 210.4
		target := 220.5
		second := 180.0
		bed := 60.4
		chamberTarget := 25.0
		percent := 8.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p-run": {
					PrintJobID:   "other-job",
					PrintPercent: &percent,
					Heaters: []realtime.Heater{
						{Kind: "nozzle", Index: 0, Current: &current, Target: &target},
						{Kind: "nozzle", Index: 1, Current: &second},
						{Kind: "bed", Index: 0, Current: &bed},
						{Kind: "chamber", Index: 0, Target: &chamberTarget},
						{Kind: "nozzle", Index: 2},
					},
				},
			}
		})
		page := renderPrinters(t, srv)
		assertPanelShell(t, page)
		frag := panelFragment(t, page, "p-run")
		assertPanelHeading(t, frag, "Runner", "Printing")
		assertPanelTemps(t, frag,
			"Nozzle 210° / 221°",
			"Nozzle 2 180°",
			"Bed 60°",
			"Chamber \u2014 / 25°",
		)
		if strings.Contains(frag, "Nozzle 3") {
			t.Fatalf("heater with neither value rendered:\n%s", frag)
		}
		assertPanelJob(t, frag, "Widget", buildURI, true)
		if strings.Contains(frag, partURI) {
			t.Fatalf("thumbnail used thumbnailUri:\n%s", frag)
		}
		assertClassText(t, frag, "progress", "43%")
		assertClassText(t, frag, "time-left", "1h 12m")
		if strings.Contains(frag, "8%") {
			t.Fatalf("stat for another print job supplied progress:\n%s", frag)
		}
		if strings.Contains(frag, `id="panel-job-error"`) {
			t.Fatalf("printing fragment has #panel-job-error:\n%s", frag)
		}
	})

	t.Run("job name", func(t *testing.T) {
		t.Run("label", func(t *testing.T) {
			job := runningJob("printing", buildURI, "")
			job.Label = "Plate 1"
			api := newRunningClient(job, &printago.PrintTelemetry{Percent: float64Ptr(1), TimeRemaining: float64Ptr(30)})
			frag := panelFragment(t, renderPrinters(t, newPrintersServer(t, api)), "p-run")
			assertPanelHeading(t, frag, "Runner", "Printing")
			assertPanelJob(t, frag, "Plate 1", buildURI, true)
			assertClassText(t, frag, "progress", "1%")
			got, ok := classText(frag, "time-left")
			if !ok || html.UnescapeString(strings.TrimSpace(got)) != "<1m" {
				t.Fatalf(".time-left = %q, want <1m\n%s", got, frag)
			}
			assertNoPanelTemps(t, frag)
		})

		t.Run("print job", func(t *testing.T) {
			api := newRunningClient(runningJob("paused", "", ""), nil)
			frag := panelFragment(t, renderPrinters(t, newPrintersServer(t, api)), "p-run")
			assertPanelHeading(t, frag, "Runner", "Paused")
			assertPanelJob(t, frag, "Print job", "", true)
			assertNoPanelProgress(t, frag)
			assertNoPanelTemps(t, frag)
		})
	})

	t.Run("sending", func(t *testing.T) {
		job := runningJob("sending-to-printer", buildURI, partURI)
		job.PartName = "Widget"
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(0),
			TimeRemaining: float64Ptr(90),
		})
		frag := panelFragment(t, renderPrinters(t, newPrintersServer(t, api)), "p-run")
		assertPanelHeading(t, frag, "Runner", "Sending")
		assertPanelJob(t, frag, "Widget", buildURI, true)
		if strings.Contains(frag, partURI) {
			t.Fatalf("thumbnail used thumbnailUri:\n%s", frag)
		}
		assertClassText(t, frag, "progress", "0%")
		assertClassText(t, frag, "time-left", "1m")
		assertNoPanelTemps(t, frag)
	})

	t.Run("error", func(t *testing.T) {
		job := runningJob("paused", "", "")
		job.PartName = "Bracket"
		job.Label = "not shown"
		stored := "filament runout"
		job.ErrorMessage = &stored
		const full = "nozzle clog on the left extruder and then the right"
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
			Event:         &printago.TelemetryEvent{Severity: "error", Message: full},
		})
		srv := newPrintersServer(t, api)
		current := 210.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p-run": {Heaters: []realtime.Heater{{Kind: "nozzle", Index: 0, Current: &current}}},
			}
		})
		frag := panelFragment(t, renderPrinters(t, srv), "p-run")
		assertPanelHeading(t, frag, "Runner", "Error")
		assertPanelJob(t, frag, "Bracket", "", true)
		if strings.Contains(frag, "not shown") || strings.Contains(frag, stored) {
			t.Fatalf("error fragment used the label or errorMessage:\n%s", frag)
		}
		want := `<div id="panel-job-error">` + full + `</div>`
		if !strings.Contains(frag, want) {
			t.Fatalf("#panel-job-error = want %q\n%s", full, frag)
		}
		assertNoPanelProgress(t, frag)
		assertPanelTemps(t, frag, "Nozzle 210°")
	})

	t.Run("ready", func(t *testing.T) {
		const id = "p-yes"
		api := newAssignedClient(readyPrinter(id, "Ready Yes", true))
		job := pendingPreviewJob("job-yes", buildURI, partURI)
		job.Label = "Queue label"
		api.jobs = []printago.PrintJob{job}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-yes", id))))
		frag := panelFragment(t, page, id)
		assertPanelHeading(t, frag, "Ready Yes", "Ready")
		assertPanelJob(t, frag, "Queue label", buildURI, true)
		if strings.Contains(frag, partURI) {
			t.Fatalf("thumbnail used thumbnailUri:\n%s", frag)
		}
		assertNoPanelProgress(t, frag)
		assertNoPanelTemps(t, frag)
		if strings.Contains(frag, `id="panel-job-error"`) {
			t.Fatalf("ready fragment has #panel-job-error:\n%s", frag)
		}
	})

	t.Run("unmatched", func(t *testing.T) {
		const (
			id  = "p-idle"
			uri = "https://cdn.example/unassigned.png"
		)
		api := newAssignedClient(readyPrinter(id, "Idle", true))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-other", uri, "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-other", "p-other"))))
		frag := panelFragment(t, page, id)
		assertPanelHeading(t, frag, "Idle", "Unmatched")
		assertNoPanelJob(t, frag)
		assertNoPanelTemps(t, frag)
		if strings.Contains(frag, uri) {
			t.Fatalf("unmatched fragment showed the other job:\n%s", frag)
		}
	})

	t.Run("offline", func(t *testing.T) {
		const (
			id        = "p-off"
			activeURI = "https://cdn.example/printing.png"
			nextURI   = "https://cdn.example/offline-next.png"
		)
		jobID := "job-printing"
		api := newAssignedClient(printago.Printer{
			ID:            id,
			Name:          "Down",
			IsOnline:      false,
			PrintingJobID: &jobID,
		})
		api.activeJobs = []printago.PrintJob{{
			ID:                jobID,
			Status:            "printing",
			PartName:          "Secret",
			BuildThumbnailURI: uriPtr(activeURI),
		}}
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-pending", nextURI, "")}
		srv := newPrintersPlanServer(t, api, assignedPlan(row("job-pending", id)))
		bed := 40.2
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {PrintJobID: "other-job", Heaters: []realtime.Heater{
					{Kind: "nozzle", Index: 0},
					{Kind: "bed", Index: 0, Current: &bed},
				}},
			}
		})
		frag := panelFragment(t, renderPrinters(t, srv), id)
		assertPanelHeading(t, frag, "Down", "Offline")
		assertNoPanelJob(t, frag)
		assertPanelTemps(t, frag, "Bed 40°")
		if strings.Contains(frag, activeURI) || strings.Contains(frag, nextURI) || strings.Contains(frag, "Secret") || strings.Contains(frag, "Nozzle") {
			t.Fatalf("offline fragment showed a job or an empty heater:\n%s", frag)
		}
	})

	t.Run("degraded", func(t *testing.T) {
		runJob := "job-run"
		api := newAssignedClient(
			printago.Printer{ID: "p-off", Name: "Down", IsOnline: false},
			printago.Printer{ID: "p-idle", Name: "Idle", IsOnline: true},
			printago.Printer{ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob},
		)
		api.jobsErr = errors.New("disk full")
		srv := newPrintersServer(t, api)
		nozzle := 200.0
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p-run": {Heaters: []realtime.Heater{{Kind: "nozzle", Index: 0, Current: &nozzle}}},
			}
		})
		page := renderPrinters(t, srv)
		assertPanelShell(t, page)
		run := panelFragment(t, page, "p-run")
		assertPanelHeading(t, run, "Runner", "Running")
		assertNoPanelJob(t, run)
		assertPanelTemps(t, run, "Nozzle 200°")
		off := panelFragment(t, page, "p-off")
		assertPanelHeading(t, off, "Down", "Offline")
		assertNoPanelJob(t, off)
		assertNoPanelTemps(t, off)
		idle := panelFragment(t, page, "p-idle")
		assertPanelHeading(t, idle, "Idle", "Unmatched")
		assertNoPanelJob(t, idle)
		assertNoPanelTemps(t, idle)
	})
}

func TestPrintersPageJobControls(t *testing.T) {
	const jobID = "job-run"

	t.Run("printing", func(t *testing.T) {
		assertJobActions(t, runningPanel(t, "printing"), jobID, true, false)
	})

	t.Run("sending", func(t *testing.T) {
		assertJobActions(t, runningPanel(t, "sending-to-printer"), jobID, true, false)
	})

	t.Run("paused", func(t *testing.T) {
		assertJobActions(t, runningPanel(t, "paused"), jobID, false, true)
	})

	t.Run("error", func(t *testing.T) {
		job := runningJob("paused", "", "")
		api := newRunningClient(job, &printago.PrintTelemetry{
			Event: &printago.TelemetryEvent{Severity: "error", Message: "nozzle clog"},
		})
		frag := panelTemplate(t, renderPrinters(t, newPrintersServer(t, api)), "p-run")
		assertJobActions(t, frag, jobID, false, false)
	})

	t.Run("ready", func(t *testing.T) {
		const id = "p-yes"
		api := newAssignedClient(readyPrinter(id, "Ready Yes", true))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-yes", "", "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-yes", id))))
		assertNoJobActions(t, panelTemplate(t, page, id))
	})

	t.Run("unmatched", func(t *testing.T) {
		const id = "p-idle"
		api := newAssignedClient(readyPrinter(id, "Idle", true))
		page := renderPrinters(t, newPrintersServer(t, api))
		assertNoJobActions(t, panelTemplate(t, page, id))
	})

	t.Run("offline", func(t *testing.T) {
		const id = "p-off"
		activeID := "job-printing"
		api := newAssignedClient(printago.Printer{
			ID:            id,
			Name:          "Down",
			IsOnline:      false,
			PrintingJobID: &activeID,
		})
		api.activeJobs = []printago.PrintJob{{ID: activeID, Status: "printing", PartName: "Secret"}}
		frag := panelTemplate(t, renderPrinters(t, newPrintersServer(t, api)), id)
		assertNoJobActions(t, frag)
	})
}

func TestPrintersPagePrinterControls(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		const id = "p-yes"
		api := newAssignedClient(readyPrinter(id, "Ready Yes", true))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-yes", "", "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-yes", id))))
		assertIdlePrinterCommands(t, page, id, false, false, false, false)
	})

	t.Run("waiting", func(t *testing.T) {
		const id = "p-wait"
		api := newAssignedClient(readyPrinter(id, "Wait", false))
		api.jobs = []printago.PrintJob{pendingPreviewJob("job-wait", "", "")}
		page := renderPrinters(t, newPrintersPlanServer(t, api, assignedPlan(row("job-wait", id))))
		assertIdlePrinterCommands(t, page, id, false, false, false, false)
	})

	t.Run("unmatched", func(t *testing.T) {
		const id = "p-idle"
		api := newAssignedClient(readyPrinter(id, "Idle", true))
		page := renderChamber(t, newPrintersServer(t, api), id, "off")
		assertIdlePrinterCommands(t, page, id, false, false, false, false)
	})

	t.Run("offline", func(t *testing.T) {
		const id = "p-off"
		activeID := "job-printing"
		api := newAssignedClient(printago.Printer{
			ID:            id,
			Name:          "Down",
			IsOnline:      false,
			PrintingJobID: &activeID,
		})
		api.activeJobs = []printago.PrintJob{{ID: activeID, Status: "printing", PartName: "Secret"}}
		page := renderChamber(t, newPrintersServer(t, api), id, "on")
		assertIdlePrinterCommands(t, page, id, false, false, false, true)
	})

	t.Run("printing", func(t *testing.T) {
		page := renderJobChamber(t, "printing", nil, "on")
		assertCurrentJobCommands(t, page, "p-run", "job-run", true, false, true)
	})

	t.Run("paused", func(t *testing.T) {
		page := renderJobChamber(t, "paused", nil, "off")
		assertCurrentJobCommands(t, page, "p-run", "job-run", false, true, false)
	})

	t.Run("sending", func(t *testing.T) {
		page := renderJobChamber(t, "sending-to-printer", nil, "lamp")
		assertCurrentJobCommands(t, page, "p-run", "job-run", true, false, false)
	})

	t.Run("error", func(t *testing.T) {
		sample := &printago.PrintTelemetry{
			Event: &printago.TelemetryEvent{Severity: "error", Message: "nozzle clog"},
		}
		page := renderJobChamber(t, "paused", sample, "")
		assertCurrentJobCommands(t, page, "p-run", "job-run", false, false, false)
	})

	t.Run("degraded running", func(t *testing.T) {
		runJob := "job-run"
		api := newAssignedClient(
			printago.Printer{ID: "p-off", Name: "Down", IsOnline: false},
			printago.Printer{ID: "p-idle", Name: "Idle", IsOnline: true},
			printago.Printer{ID: "p-run", Name: "Runner", IsOnline: true, PrintingJobID: &runJob},
		)
		api.jobsErr = errors.New("disk full")
		srv := newPrintersServer(t, api)
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				"p-run": {ChamberLight: "on"},
			}
		})
		page := renderPrinters(t, srv)
		run := panelTemplate(t, page, "p-run")
		if strings.Contains(run, `action="/printers/command"`) || strings.Contains(run, "Stop the printer?") {
			t.Fatalf("degraded running posts a printer command:\n%s", run)
		}
		assertNoJobActions(t, run)
		assertChamberCheckbox(t, page, "p-run", true)
		assertIdlePrinterCommands(t, page, "p-idle", false, false, false, false)
		assertIdlePrinterCommands(t, page, "p-off", false, false, false, false)
	})
}

func renderChamber(t *testing.T, srv *Server, id, light string) string {
	t.Helper()
	if light != "" {
		srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
			return map[string]realtime.PrinterStat{
				id: {ChamberLight: light},
			}
		})
	}
	return renderPrinters(t, srv)
}

func renderJobChamber(t *testing.T, status string, sample *printago.PrintTelemetry, light string) string {
	t.Helper()
	api := newRunningClient(runningJob(status, "", ""), sample)
	return renderChamber(t, newPrintersServer(t, api), "p-run", light)
}

func assertIdlePrinterCommands(t *testing.T, page, id string, pauseOn, resumeOn, stopOn, chamberOn bool) {
	t.Helper()
	frag := panelTemplate(t, page, id)
	assertPrinterCommand(t, frag, "pause-print", id, "pause", "", pauseOn)
	assertPrinterCommand(t, frag, "resume-print", id, "resume", "", resumeOn)
	assertPrinterCommand(t, frag, "stop-print", id, "stop", "return confirm('Stop the printer?')", stopOn)
	assertNoJobActions(t, frag)
	assertNoPanelControls(t, page)
	assertChamberCheckbox(t, page, id, chamberOn)
}

func assertCurrentJobCommands(t *testing.T, page, id, jobID string, pauseOn, resumeOn, chamberOn bool) {
	t.Helper()
	frag := panelTemplate(t, page, id)
	assertJobActions(t, frag, jobID, pauseOn, resumeOn)
	if strings.Contains(frag, `action="/printers/command"`) {
		t.Fatalf("current job posts /printers/command:\n%s", frag)
	}
	assertNoPanelControls(t, page)
	assertChamberCheckbox(t, page, id, chamberOn)
}

func assertPrinterCommand(t *testing.T, frag, controlID, printerID, command, onsubmit string, enabled bool) {
	t.Helper()
	assertJobAction(t, frag, controlID, "/printers/command", printerID, enabled, onsubmit)
	if got := hiddenInput(t, formAroundID(t, frag, controlID), "command"); got != command {
		t.Fatalf("#%s command = %s, want %s", controlID, got, command)
	}
}

func runningPanel(t *testing.T, status string) string {
	t.Helper()
	api := newRunningClient(runningJob(status, "", ""), nil)
	return panelTemplate(t, renderPrinters(t, newPrintersServer(t, api)), "p-run")
}

func assertJobActions(t *testing.T, frag, jobID string, pauseOn, resumeOn bool) {
	t.Helper()
	assertJobAction(t, frag, "pause-print", "/printers/jobs/pause", jobID, pauseOn, "")
	assertJobAction(t, frag, "resume-print", "/printers/jobs/resume", jobID, resumeOn, "")
	assertJobAction(t, frag, "stop-print", "/printers/jobs/cancel", jobID, true, "return confirm('Cancel this job?')")
}

func assertJobAction(t *testing.T, frag, id, action, jobID string, enabled bool, onsubmit string) {
	t.Helper()
	form := formAroundID(t, frag, id)
	open := form[:strings.Index(form, ">")+1]
	if !strings.Contains(open, `method="POST"`) || !strings.Contains(open, `action="`+action+`"`) {
		t.Fatalf("#%s form = %s, want POST %s", id, open, action)
	}
	if onsubmit == "" {
		if strings.Contains(open, "onsubmit") || strings.Contains(form, "confirm(") {
			t.Fatalf("#%s form has a confirm:\n%s", id, form)
		}
	} else if !strings.Contains(open, `onsubmit="`+onsubmit+`"`) {
		t.Fatalf("#%s onsubmit = %s, want %s", id, open, onsubmit)
	}
	hidden := `<input type="hidden" name="id" value="` + jobID + `">`
	if !strings.Contains(form, hidden) {
		t.Fatalf("#%s form = want %s\n%s", id, hidden, form)
	}
	tag := openTagAtID(t, form, id)
	if !strings.Contains(tag, `type="submit"`) {
		t.Fatalf("#%s = %s, want a submit button", id, tag)
	}
	if enabled == strings.Contains(tag, "disabled") {
		state := "enabled"
		if !enabled {
			state = "disabled"
		}
		t.Fatalf("#%s = %s, want %s", id, tag, state)
	}
}

func assertNoJobActions(t *testing.T, frag string) {
	t.Helper()
	for _, action := range []string{"/printers/jobs/pause", "/printers/jobs/resume", "/printers/jobs/cancel"} {
		if strings.Contains(frag, `action="`+action+`"`) {
			t.Fatalf("fragment posts %s:\n%s", action, frag)
		}
	}
}

func formAroundID(t *testing.T, frag, id string) string {
	t.Helper()
	at := strings.Index(frag, `id="`+id+`"`)
	if at < 0 {
		t.Fatalf("#%s missing:\n%s", id, frag)
	}
	start := strings.LastIndex(frag[:at], "<form")
	endRel := strings.Index(frag[at:], "</form>")
	if start < 0 || endRel < 0 {
		t.Fatalf("#%s is not in a form:\n%s", id, frag)
	}
	return frag[start : at+endRel+len("</form>")]
}

func assertPanelShell(t *testing.T, page string) {
	t.Helper()
	live := outerElementByID(t, page, "printers-live")
	if exactIDIndex(live, "printer-panel") >= 0 {
		t.Fatalf("#printer-panel is inside #printers-live:\n%s", live)
	}
	panel := outerDivByExactID(t, page, "printer-panel")
	tag := openTagAtID(t, panel, "printer-panel")
	if !strings.Contains(tag, "hidden") {
		t.Fatalf("#printer-panel = %s, want the hidden attribute", tag)
	}
	dialog := strings.Index(panel, `role="dialog"`)
	backdrop := exactIDIndex(panel, "printer-panel-backdrop")
	heading := exactIDIndex(panel, "printer-panel-heading")
	closeBtn := exactIDIndex(panel, "printer-panel-close")
	errBox := exactIDIndex(panel, "printer-panel-error")
	body := exactIDIndex(panel, "printer-panel-body")
	if dialog < 0 || backdrop < 0 || heading < 0 || closeBtn < 0 || errBox < 0 || body < 0 ||
		backdrop >= dialog || dialog >= heading || heading >= closeBtn || closeBtn >= errBox || errBox >= body {
		t.Fatalf("#printer-panel = want backdrop, dialog, heading, close, error, body:\n%s", panel)
	}
	if !strings.Contains(panel, `<div id="printer-panel-heading"><button type="button" id="printer-panel-close">Close</button></div>`) {
		t.Fatalf("close button missing:\n%s", panel)
	}
	if !strings.Contains(panel, `<div id="printer-panel-error"></div>`) || !strings.Contains(panel, `<div id="printer-panel-body"></div>`) {
		t.Fatalf("#printer-panel-error or #printer-panel-body is not empty:\n%s", panel)
	}
	hiddenRule := cssRule(t, page, "#printer-panel[hidden] {")
	if !strings.Contains(hiddenRule, "display: none") {
		t.Fatalf("#printer-panel[hidden] = %s, want display: none", hiddenRule)
	}
	panelRule := cssRule(t, page, "#printer-panel {")
	for _, want := range []string{"position: fixed", "inset: 0"} {
		if !strings.Contains(panelRule, want) {
			t.Fatalf("#printer-panel = %s, want %s", panelRule, want)
		}
	}
	backdropRule := cssRule(t, page, "#printer-panel-backdrop {")
	for _, want := range []string{"position: absolute", "inset: 0"} {
		if !strings.Contains(backdropRule, want) {
			t.Fatalf("#printer-panel-backdrop = %s, want %s", backdropRule, want)
		}
	}
	dialogRule := cssRule(t, page, `#printer-panel [role="dialog"] {`)
	if !strings.Contains(dialogRule, "background: #fff") {
		t.Fatalf("dialog = %s, want a white card", dialogRule)
	}
	headingRule := cssRule(t, page, "#printer-panel-heading {")
	if !strings.Contains(headingRule, "display: flex") || !strings.Contains(headingRule, "align-items: center") {
		t.Fatalf("#printer-panel-heading = %s, want a centered row", headingRule)
	}
	closeRule := cssRule(t, page, "#printer-panel-close {")
	if strings.Contains(closeRule, "position: absolute") || !strings.Contains(closeRule, "margin-left: auto") {
		t.Fatalf("#printer-panel-close = %s, want it at the end of the title row", closeRule)
	}
}

func panelFragment(t *testing.T, page, id string) string {
	t.Helper()
	assertNoPanelControls(t, page)
	return panelTemplate(t, page, id)
}

func panelTemplate(t *testing.T, page, id string) string {
	t.Helper()
	marker := `<template id="panel-` + id + `">`
	article := articleByID(t, page, "printer-"+id)
	if !strings.Contains(article, marker) {
		t.Fatalf("%s is not inside #printer-%s:\n%s", marker, id, article)
	}
	rest := article[strings.Index(article, marker)+len(marker):]
	end := strings.Index(rest, "</template>")
	if end < 0 {
		t.Fatalf("template panel-%s is not closed:\n%s", id, article)
	}
	return rest[:end]
}

func assertNextLabel(t *testing.T, html string, want bool) {
	t.Helper()
	card := html
	if at := strings.Index(html, "<template"); at >= 0 {
		card = html[:at]
	}
	got := strings.Contains(card, `class="next-label">Next</div>`)
	if got != want {
		t.Fatalf("next label = %v, want %v:\n%s", got, want, card)
	}
}

func assertPanelHeading(t *testing.T, frag, name, word string) {
	t.Helper()
	title := `<div id="printer-panel-title">` + html.EscapeString(name) + `</div>`
	badge := `<span class="status-badge">` + html.EscapeString(word) + `</span>`
	if !strings.Contains(frag, title) || !strings.Contains(frag, badge) {
		t.Fatalf("panel heading = want %s %s\n%s", title, badge, frag)
	}
}

func assertLocalPrintName(t *testing.T, article, name string) {
	t.Helper()
	at := strings.Index(article, "<template")
	if at < 0 {
		t.Fatalf("panel template missing:\n%s", article)
	}
	card := article[:at]
	if strings.Contains(card, "card-job-name") {
		t.Fatalf("name is outside the placeholder:\n%s", card)
	}
	const open = `<div class="job-thumbnail-placeholder local-print-name">`
	i := strings.Index(card, open)
	if i < 0 {
		t.Fatalf("local print placeholder missing:\n%s", card)
	}
	rest := card[i+len(open):]
	end := strings.Index(rest, "</div>")
	if end < 0 || rest[:end] != name {
		got := ""
		if end >= 0 {
			got = rest[:end]
		}
		t.Fatalf("placeholder text = %q, want %q", got, name)
	}
}

func assertPanelJob(t *testing.T, frag, name, src string, filaments bool) {
	t.Helper()
	want := `<div id="panel-job-name">` + html.EscapeString(name) + `</div>`
	if !strings.Contains(frag, want) {
		t.Fatalf("#panel-job-name missing %s:\n%s", want, frag)
	}
	if src != "" {
		if !strings.Contains(frag, `<img class="job-thumbnail" src="`+src+`"`) {
			t.Fatalf("thumbnail missing %s:\n%s", src, frag)
		}
	} else if !strings.Contains(frag, `class="job-thumbnail-placeholder"`) || strings.Contains(frag, "<img") {
		t.Fatalf("empty preview = want the card placeholder:\n%s", frag)
	}
	if filaments {
		assertFilamentChip(t, frag)
	}
}

func assertPanelTemps(t *testing.T, frag string, lines ...string) {
	t.Helper()
	if !strings.Contains(frag, `id="panel-temps"`) {
		t.Fatalf("#panel-temps missing:\n%s", frag)
	}
	rest := frag
	for i, line := range lines {
		needle := `<div class="panel-temp">` + line + `</div>`
		at := strings.Index(rest, needle)
		if at < 0 {
			t.Fatalf(".panel-temp[%d] = want %q\n%s", i, line, frag)
		}
		rest = rest[at+len(needle):]
	}
	if strings.Contains(rest, `class="panel-temp"`) {
		t.Fatalf("extra .panel-temp:\n%s", frag)
	}
}

func assertNoPanelTemps(t *testing.T, frag string) {
	t.Helper()
	if strings.Contains(frag, `id="panel-temps"`) || strings.Contains(frag, `class="panel-temp"`) {
		t.Fatalf("#panel-temps present:\n%s", frag)
	}
}

func assertNoPanelJob(t *testing.T, frag string) {
	t.Helper()
	for _, needle := range []string{
		`id="panel-job-name"`,
		"job-thumbnail",
		`class="material-list"`,
		`class="filament-chip"`,
		`id="panel-job-error"`,
		`class="progress"`,
		`class="time-left"`,
	} {
		if strings.Contains(frag, needle) {
			t.Fatalf("panel job section has %s:\n%s", needle, frag)
		}
	}
}

func assertNoPanelProgress(t *testing.T, frag string) {
	t.Helper()
	if strings.Contains(frag, `class="progress"`) || strings.Contains(frag, `class="time-left"`) {
		t.Fatalf("panel progress present:\n%s", frag)
	}
}

func assertNoPanelControls(t *testing.T, page string) {
	t.Helper()
	if strings.Contains(page, ">Work<") {
		t.Fatalf("a control labeled Work is present:\n%s", page)
	}
	rest := page
	for {
		const marker = `<template id="panel-`
		at := strings.Index(rest, marker)
		if at < 0 {
			return
		}
		rest = rest[at+len(marker):]
		end := strings.Index(rest, "</template>")
		if end < 0 {
			t.Fatalf("panel template is not closed:\n%s", page)
		}
		frag := rest[:end]
		rest = rest[end+len("</template>"):]
		if currentJobFragment(frag) && strings.Contains(frag, `action="/printers/command"`) {
			t.Fatalf("printer command control is present:\n%s", frag)
		}
	}
}

// currentJobFragment is a panel that posts pause, resume, or cancel for a
// Printago job. A printer that is printing outside Printago uses the same
// badge words and posts printer commands instead.
func currentJobFragment(frag string) bool {
	return strings.Contains(frag, `action="/printers/jobs/`)
}

func exactIDIndex(page, id string) int {
	marker := `id="` + id + `"`
	from := 0
	for from < len(page) {
		rel := strings.Index(page[from:], marker)
		if rel < 0 {
			return -1
		}
		at := from + rel
		next := at + len(marker)
		if next >= len(page) || panelAttrEnd(page[next]) {
			return at
		}
		from = next
	}
	return -1
}

func panelAttrEnd(b byte) bool {
	switch b {
	case ' ', '\n', '\t', '\r', '>', '/':
		return true
	default:
		return false
	}
}

func openTagAtID(t *testing.T, page, id string) string {
	t.Helper()
	at := exactIDIndex(page, id)
	if at < 0 {
		t.Fatalf("#%s missing:\n%s", id, page)
	}
	start := strings.LastIndex(page[:at], "<")
	end := strings.Index(page[at:], ">")
	if start < 0 || end < 0 {
		t.Fatalf("#%s tag is not closed:\n%s", id, page)
	}
	return page[start : at+end+1]
}

func outerDivByExactID(t *testing.T, page, id string) string {
	t.Helper()
	at := exactIDIndex(page, id)
	if at < 0 {
		t.Fatalf("#%s missing:\n%s", id, page)
	}
	start := strings.LastIndex(page[:at], "<div")
	if start < 0 {
		t.Fatalf("#%s is not on a div:\n%s", id, page)
	}
	rest := page[start:]
	depth := 0
	for pos := 0; pos < len(rest); {
		nextOpen := strings.Index(rest[pos:], "<div")
		nextClose := strings.Index(rest[pos:], "</div>")
		if nextClose < 0 {
			t.Fatalf("#%s is not closed:\n%s", id, page)
		}
		if nextOpen >= 0 && nextOpen < nextClose {
			depth++
			pos += nextOpen + len("<div")
			continue
		}
		depth--
		pos += nextClose + len("</div>")
		if depth == 0 {
			return rest[:pos]
		}
	}
	t.Fatalf("#%s is not closed:\n%s", id, page)
	return ""
}

func assertPrinterBadge(t *testing.T, pageHTML, id, name, word, status string) {
	t.Helper()
	var article string
	switch status {
	case "running":
		article = assertRunningBlock(t, pageHTML, id)
	case "offline":
		article = assertStatusBlock(t, pageHTML, id, status, "#94a3b8")
	case "error":
		article = assertStatusBlock(t, pageHTML, id, status, "#dc2626")
	case "ready":
		article = assertStatusBlock(t, pageHTML, id, status, "#16a34a")
	case "unmatched":
		article = assertStatusBlock(t, pageHTML, id, status, "#ea580c")
	default:
		t.Fatalf("status %q", status)
	}
	head := `<div class="printer-head"><div class="printer-name">` + html.EscapeString(name) + `</div><span class="status-badge">` + html.EscapeString(word) + `</span>`
	at := strings.Index(article, head)
	if at < 0 {
		t.Fatalf("#printer-%s = %s, want %s", id, article, head)
	}
	rest := article[at+len(head):]
	end := strings.Index(rest, "</div>")
	if end < 0 || !strings.Contains(rest[:end], `id="ready-`+id+`"`) {
		t.Fatalf("#printer-%s ready checkbox is outside the printer head:\n%s", id, article)
	}
	if strings.Index(article, `class="status-badge"`) > strings.Index(article, `id="ready-`+id+`"`) {
		t.Fatalf("#printer-%s badge is not left of #ready-%s:\n%s", id, id, article)
	}
	if status != "running" {
		tag := readyInput(t, article, id)
		if strings.Contains(tag, "disabled") {
			t.Fatalf("#ready-%s = %s, want enabled when data-status is %s", id, tag, status)
		}
	}
	assertBadgeChrome(t, pageHTML)
}

func assertBadgeChrome(t *testing.T, pageHTML string) {
	t.Helper()
	card := cssRule(t, pageHTML, "article.printer {")
	for _, want := range []string{"width: 240px", "height: 320px"} {
		if !strings.Contains(card, want) {
			t.Fatalf("article.printer = %s, want %s", card, want)
		}
	}
	name := cssRule(t, pageHTML, ".printer-name {")
	for _, want := range []string{
		"flex: 1",
		"min-width: 0",
		"white-space: nowrap",
		"overflow: hidden",
		"text-overflow: ellipsis",
	} {
		if !strings.Contains(name, want) {
			t.Fatalf(".printer-name = %s, want %s", name, want)
		}
	}
	head := cssRule(t, pageHTML, ".printer-head {")
	for _, want := range []string{"display: flex", "align-items: center", "padding: 12px 12px 8px 12px"} {
		if !strings.Contains(head, want) {
			t.Fatalf(".printer-head = %s, want %s", head, want)
		}
	}
	badge := cssRule(t, pageHTML, ".status-badge {")
	if !strings.Contains(badge, "flex-shrink: 0") || strings.Contains(badge, "position: absolute") {
		t.Fatalf(".status-badge = %s, want a flex item to the left of the checkbox", badge)
	}
	box := cssRule(t, pageHTML, `.printer-head input[type="checkbox"] {`)
	if strings.Contains(box, "position: absolute") || !strings.Contains(box, "margin: 0") {
		t.Fatalf("ready checkbox = %s, want it centered with the status text", box)
	}
	form := cssRule(t, pageHTML, ".printer-head form {")
	if !strings.Contains(form, "align-items: center") {
		t.Fatalf("ready form = %s, want it centered with the status text", form)
	}
	bar := cssRule(t, pageHTML, "article.printer.status-running::before {")
	if !strings.Contains(bar, "#2563eb") {
		t.Fatalf("running bar = %s, want #2563eb", bar)
	}
}

func cssRule(t *testing.T, pageHTML, selector string) string {
	t.Helper()
	i := strings.Index(pageHTML, selector)
	if i < 0 {
		t.Fatalf("css rule %s missing:\n%s", selector, pageHTML)
	}
	rest := pageHTML[i:]
	end := strings.Index(rest, "}")
	if end < 0 {
		t.Fatalf("css rule %s is not closed:\n%s", selector, pageHTML)
	}
	return rest[:end+1]
}

func TestPrintersPageErrorOverlay(t *testing.T) {
	const (
		printerID = "p-run"
		buildURI  = "https://cdn.example/failed.png"
		partURI   = "https://cdn.example/failed-part.png"
	)

	t.Run("failed job", func(t *testing.T) {
		job := runningJob("failed", buildURI, partURI)
		message := "filament runout"
		job.ErrorMessage = &message
		api := newRunningClient(job, nil)
		api.printers[0].ConfirmedReady = true

		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertStatusBlock(t, page, printerID, "error", "#dc2626")
		assertJobThumbnail(t, article, buildURI, partURI)
		assertFilamentChip(t, article)
		assertClassText(t, article, "error-overlay", "filament runout")
		assertOverlayTitleEqualsText(t, article)
		assertOverlayOnThumbnail(t, article)
		assertNoProgress(t, article)
		assertReadyToggle(t, article, printerID, true)
		assertErrorOverlayStyle(t, page)
	})

	t.Run("empty message", func(t *testing.T) {
		job := runningJob("failed", buildURI, partURI)
		empty := ""
		job.ErrorMessage = &empty
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
		})

		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertStatusBlock(t, page, printerID, "error", "#dc2626")
		assertJobThumbnail(t, article, buildURI, partURI)
		assertFilamentChip(t, article)
		assertClassText(t, article, "error-overlay", "Error")
		assertOverlayTitleEqualsText(t, article)
		assertOverlayOnThumbnail(t, article)
		assertNoProgress(t, article)
		assertReadyToggle(t, article, printerID, false)
	})

	t.Run("paused error event", func(t *testing.T) {
		job := runningJob("paused", buildURI, partURI)
		message := "filament runout"
		job.ErrorMessage = &message
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(90),
			Event:         &printago.TelemetryEvent{Severity: "error", Message: "nozzle clog"},
		})

		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertStatusBlock(t, page, printerID, "error", "#dc2626")
		assertClassText(t, article, "error-overlay", "nozzle clog")
		assertOverlayTitleEqualsText(t, article)
		if strings.Contains(article, "filament runout") {
			t.Fatalf("overlay used the job errorMessage:\n%s", article)
		}
		assertJobThumbnail(t, article, buildURI, partURI)
		assertFilamentChip(t, article)
		assertOverlayOnThumbnail(t, article)
		assertNoProgress(t, article)
		assertReadyToggle(t, article, printerID, false)
	})

	t.Run("paused info event", func(t *testing.T) {
		// The cache stores only the latest event, so an older error is this info event.
		job := runningJob("paused", buildURI, partURI)
		api := newRunningClient(job, &printago.PrintTelemetry{
			Percent:       float64Ptr(42.5),
			TimeRemaining: float64Ptr(4332),
			Event:         &printago.TelemetryEvent{Severity: "info", Message: "heating"},
		})

		page := renderPrinters(t, newPrintersServer(t, api))
		article := assertRunningBlock(t, page, printerID)
		if strings.Contains(article, "error-overlay") {
			t.Fatalf("info event rendered .error-overlay:\n%s", article)
		}
		assertClassText(t, article, "progress", "43%")
		assertClassText(t, article, "time-left", "1h 12m")
	})
}

func TestPrintersPageSharedNextJobIgnoresBuildPlate(t *testing.T) {
	const (
		earlyURI = "https://cdn.example/early.png"
		lateURI  = "https://cdn.example/late.png"
	)

	t.Run("shared earliest job", func(t *testing.T) {
		api := newAssignedClient(
			readyPrinter("p-a", "Alpha", true),
			readyPrinter("p-b", "Beta", false),
		)
		child := previewJob("job-child", "https://cdn.example/child.png", 0)
		parent := "plate"
		child.ParentJobID = &parent
		api.jobs = []printago.PrintJob{
			previewJob("job-late", lateURI, 9),
			child,
			previewJob("job-early", earlyURI, 1),
		}
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
			matchedGroup("job-early", "p-a", "p-b"),
			matchedGroup("job-late", "p-a", "p-b"),
			matchedGroup("job-child", "p-a", "p-b"),
		}}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		if strings.Contains(page, `class="error"`) {
			t.Fatalf("shared next job rendered a banner:\n%s", page)
		}
		alpha := assertStatusBlock(t, page, "p-a", "ready", "#16a34a")
		beta := assertStatusBlock(t, page, "p-b", "ready", "#16a34a")
		assertJobThumbnail(t, alpha, earlyURI, "")
		assertJobThumbnail(t, beta, earlyURI, "")
		assertFilamentChip(t, alpha)
		assertFilamentChip(t, beta)
		if strings.Contains(alpha, lateURI) || strings.Contains(beta, lateURI) || strings.Contains(page, "child.png") {
			t.Fatalf("shared block showed a later or parented job:\n%s", page)
		}
		assertGroupCalls(t, api, []string{"job-early", "job-late"})
		assertTroubleshootCalls(t, api)
		limit, ok := api.groupDeadline()
		if !ok || limit <= 0 || limit > 10*time.Second {
			t.Fatalf("group matching deadline = %s (set %v), want a 10s timeout", limit, ok)
		}
	})

	t.Run("printer id pin", func(t *testing.T) {
		const (
			pinURI   = "https://cdn.example/pin.png"
			laterURI = "https://cdn.example/later.png"
		)
		api := newAssignedClient(
			readyPrinter("p-named", "Named", true),
			readyPrinter("p-other", "Other", false),
		)
		api.jobs = []printago.PrintJob{
			previewJob("job-later", laterURI, 4),
			previewJob("job-pin", pinURI, 1),
		}
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
			{
				MemberPrintJobIDs:        []string{"job-pin"},
				RepresentativePrintJobID: "job-pin",
				Printers: []printago.MatchPrinterVerdict{
					{PrinterID: "p-named", FirstFailedCheck: "tags-match"},
					{PrinterID: "p-other", FirstFailedCheck: "material-match"},
				},
			},
			matchedGroup("job-later", "p-named", "p-other"),
		}}
		api.troubleByID = map[string]printago.MatchingTroubleshootResult{
			"job-pin": tagTrouble("p-named", printago.TroubleshootComparison{
				Key: "printer.id", Requirement: "p-named", Matched: false,
			}),
		}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		named := assertStatusBlock(t, page, "p-named", "ready", "#16a34a")
		other := assertStatusBlock(t, page, "p-other", "ready", "#16a34a")
		assertJobThumbnail(t, named, pinURI, "")
		assertJobThumbnail(t, other, laterURI, "")
		if strings.Contains(named, laterURI) || strings.Contains(other, pinURI) {
			t.Fatalf("printer.id pin leaked onto the other printer:\n%s", page)
		}
		assertGroupCalls(t, api, []string{"job-later", "job-pin"})
		assertTroubleshootCalls(t, api, "job-pin")
	})

	t.Run("partial filament", func(t *testing.T) {
		const uri = "https://cdn.example/partial.png"
		api := newAssignedClient(readyPrinter("p-part", "Partial", true))
		api.jobs = []printago.PrintJob{previewJob("job-part", uri, 1)}
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{{
			MemberPrintJobIDs:        []string{"job-part"},
			RepresentativePrintJobID: "job-part",
			Printers: []printago.MatchPrinterVerdict{
				{PrinterID: "p-part", FirstFailedCheck: "material-match"},
			},
		}}}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		article := assertStatusBlock(t, page, "p-part", "unmatched", "#ea580c")
		assertNoJobPreview(t, article)
		if strings.Contains(article, uri) {
			t.Fatalf("partial filament match showed the job:\n%s", article)
		}
		assertGroupCalls(t, api, []string{"job-part"})
		assertTroubleshootCalls(t, api)
	})

	t.Run("build plate tag", func(t *testing.T) {
		const uri = "https://cdn.example/plate.png"
		api := newAssignedClient(readyPrinter("p-plate", "Plate", true))
		api.jobs = []printago.PrintJob{previewJob("job-plate", uri, 1)}
		api.groupResult = tagsMatchGroup("job-plate", "p-plate")
		api.troubleByID = map[string]printago.MatchingTroubleshootResult{
			"job-plate": tagTrouble("p-plate", printago.TroubleshootComparison{
				Key: "build_plate_textured", Requirement: "build_plate_textured", Matched: false,
			}),
		}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		article := assertStatusBlock(t, page, "p-plate", "ready", "#16a34a")
		assertJobThumbnail(t, article, uri, "")
		assertFilamentChip(t, article)
		assertGroupCalls(t, api, []string{"job-plate"})
		assertTroubleshootCalls(t, api, "job-plate")
	})

	t.Run("user tags missing nozzle", func(t *testing.T) {
		const uri = "https://cdn.example/nozzle.png"
		printer := readyPrinter("p-nozzle", "Nozzle", true)
		printer.Tags = []string{"build_plate_textured"}
		api := newAssignedClient(printer)
		api.jobs = []printago.PrintJob{previewJob("job-nozzle", uri, 1)}
		api.groupResult = tagsMatchGroup("job-nozzle", "p-nozzle")
		api.troubleByID = map[string]printago.MatchingTroubleshootResult{
			"job-nozzle": tagTrouble("p-nozzle", printago.TroubleshootComparison{
				Key: "user.tags", Requirement: "&=build_plate_textured|nozzle_0.4", Matched: false,
			}),
		}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		article := assertStatusBlock(t, page, "p-nozzle", "unmatched", "#ea580c")
		assertNoJobPreview(t, article)
		if strings.Contains(article, uri) {
			t.Fatalf("missing nozzle showed the job:\n%s", article)
		}
		assertGroupCalls(t, api, []string{"job-nozzle"})
		assertTroubleshootCalls(t, api, "job-nozzle")
	})

	t.Run("offline printers", func(t *testing.T) {
		api := newAssignedClient(
			printago.Printer{ID: "p-off-a", Name: "Off A"},
			printago.Printer{ID: "p-off-b", Name: "Off B"},
		)
		api.jobs = []printago.PrintJob{previewJob("job-early", earlyURI, 1)}
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
			matchedGroup("job-early", "p-off-a", "p-off-b"),
		}}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		assertStatusBlock(t, page, "p-off-a", "offline", "#94a3b8")
		assertStatusBlock(t, page, "p-off-b", "offline", "#94a3b8")
		assertNoGroupMatching(t, api)
	})

	t.Run("current jobs", func(t *testing.T) {
		const activeURI = "https://cdn.example/active.png"
		jobA := "job-active-a"
		jobB := "job-active-b"
		api := newAssignedClient(
			printago.Printer{ID: "p-busy-a", Name: "Busy A", IsOnline: true, PrintingJobID: &jobA},
			printago.Printer{ID: "p-busy-b", Name: "Busy B", IsOnline: true, PrintingJobID: &jobB},
		)
		api.activeJobs = []printago.PrintJob{
			{ID: jobA, Status: "printing", BuildThumbnailURI: uriPtr(activeURI)},
			{ID: jobB, Status: "printing", BuildThumbnailURI: uriPtr(activeURI)},
		}
		api.jobs = []printago.PrintJob{previewJob("job-early", earlyURI, 1)}
		api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
			matchedGroup("job-early", "p-busy-a", "p-busy-b"),
		}}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		assertStatusBlock(t, page, "p-busy-a", "running", "#2563eb")
		assertStatusBlock(t, page, "p-busy-b", "running", "#2563eb")
		if strings.Contains(page, earlyURI) {
			t.Fatalf("busy printers showed the pending job:\n%s", page)
		}
		assertNoGroupMatching(t, api)
	})

	t.Run("truncated groups", func(t *testing.T) {
		const (
			firstURI = "https://cdn.example/truncated-a.png"
			retryURI = "https://cdn.example/truncated-b.png"
			childURI = "https://cdn.example/truncated-child.png"
		)
		api := newAssignedClient(readyPrinter("p-1", "One", true))
		child := previewJob("job-child", childURI, 0)
		parent := "plate"
		child.ParentJobID = &parent
		api.jobs = []printago.PrintJob{
			previewJob("job-b", retryURI, 2),
			child,
			previewJob("job-a", firstURI, 1),
		}
		api.groupScript = []printago.GroupMatchingResult{
			{
				Truncated: true,
				Groups: []printago.MatchGroup{{
					MemberPrintJobIDs:        []string{"job-a"},
					RepresentativePrintJobID: "job-a",
					Printers: []printago.MatchPrinterVerdict{
						{PrinterID: "p-1", FirstFailedCheck: "material-match"},
					},
				}},
			},
			{Groups: []printago.MatchGroup{matchedGroup("job-b", "p-1")}},
		}

		page := renderPrinters(t, newDisabledPlanServer(t, api))
		article := assertStatusBlock(t, page, "p-1", "ready", "#16a34a")
		assertJobThumbnail(t, article, retryURI, "")
		if strings.Contains(article, firstURI) || strings.Contains(page, "truncated-child") {
			t.Fatalf("truncated preview used the wrong job:\n%s", page)
		}
		assertGroupCalls(t, api, []string{"job-a", "job-b"}, []string{"job-b"})
		assertTroubleshootCalls(t, api)
	})
}

func TestPrintersPageMatchKeySkipsSecondCall(t *testing.T) {
	const earlyURI = "https://cdn.example/cached.png"
	material := "mat-pla"
	variant := "var-crimson"
	alpha := readyPrinter("p-a", "Alpha", true)
	alpha.Tags = []string{"nozzle_0.4", "build_plate_smooth"}
	beta := readyPrinter("p-b", "Beta", false)
	beta.Tags = []string{"nozzle_0.4"}
	api := newAssignedClient(alpha, beta)
	api.slots = []printago.PrinterSlot{{
		ID:         "slot-1",
		PrinterID:  "p-a",
		MaterialID: &material,
		VariantID:  &variant,
	}}
	api.jobs = []printago.PrintJob{previewJob("job-early", earlyURI, 1)}
	api.groupResult = tagsMatchGroup("job-early", "p-a", "p-b")
	api.troubleByID = map[string]printago.MatchingTroubleshootResult{
		"job-early": tagTroubleBoth(
			printago.TroubleshootComparison{Key: "build_plate_textured", Requirement: "build_plate_textured", Matched: false},
			"p-a", "p-b",
		),
	}

	srv := newDisabledPlanServer(t, api)
	ctx := context.Background()
	first := srv.BuildPrintersView(ctx)
	second := srv.BuildPrintersView(ctx)
	if first.HTML == "" || first.HTML != second.HTML {
		t.Fatalf("second view changed the blocks:\nfirst:\n%s\nsecond:\n%s", first.HTML, second.HTML)
	}
	if strings.Count(first.HTML, `data-status="ready"`) != 2 || !strings.Contains(first.HTML, earlyURI) {
		t.Fatalf("cached blocks = %s, want both printers ready with %s", first.HTML, earlyURI)
	}
	assertGroupCalls(t, api, []string{"job-early"})
	assertTroubleshootCalls(t, api, "job-early")

	t.Run("variant id", func(t *testing.T) {
		other := "var-other"
		api.slots[0].VariantID = &other
		_ = srv.BuildPrintersView(ctx)
		assertGroupCalls(t, api, []string{"job-early"}, []string{"job-early"})
		assertTroubleshootCalls(t, api, "job-early", "job-early")
	})
}

func TestPreviewGroupsCanceledCallerRetries(t *testing.T) {
	const earlyURI = "https://cdn.example/canceled-retry.png"
	api, result := previewMatchFixture(earlyURI)
	srv := newDisabledPlanServer(t, api)
	gate := &gatedMatch{
		viewClient: api,
		started:    []chan struct{}{make(chan struct{})},
		release:    []chan struct{}{make(chan struct{})},
		result:     result,
	}
	srv.client = gate

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan printersView, 1)
	go func() {
		done <- srv.BuildPrintersView(ctx)
	}()
	<-gate.started[0]
	cancel()
	close(gate.release[0])
	first := <-done
	if !strings.Contains(first.HTML, "Failed to match print jobs: context canceled") {
		t.Fatalf("canceled view = %s, want the match failure", first.HTML)
	}

	srv.client = api
	second := srv.BuildPrintersView(context.Background())
	if strings.Contains(second.HTML, "Failed to match print jobs:") {
		t.Fatalf("canceled match stayed cached:\n%s", second.HTML)
	}
	if !strings.Contains(second.HTML, `data-status="ready"`) || !strings.Contains(second.HTML, earlyURI) {
		t.Fatalf("retry view = %s, want the pending job ready", second.HTML)
	}
	assertGroupCalls(t, api, []string{"job-early"}, []string{"job-early"})
}

func TestPreviewGroupsDeadlineExceededStaysCached(t *testing.T) {
	const cause = "context deadline exceeded"
	api, _ := previewMatchFixture("https://cdn.example/deadline.png")
	api.groupErr = context.DeadlineExceeded
	srv := newDisabledPlanServer(t, api)

	first := srv.BuildPrintersView(context.Background())
	second := srv.BuildPrintersView(context.Background())
	want := "Failed to match print jobs: " + cause
	if !strings.Contains(first.HTML, want) || !strings.Contains(second.HTML, want) {
		t.Fatalf("deadline views =\n%s\n%s\nwant %s", first.HTML, second.HTML, want)
	}
	if !strings.Contains(second.HTML, `data-status="unmatched"`) {
		t.Fatalf("cached deadline left the printer ready:\n%s", second.HTML)
	}
	limit, ok := api.groupDeadline()
	if !ok || limit <= 0 || limit > 10*time.Second {
		t.Fatalf("group matching deadline = %s (set %v), want the 10s child timeout", limit, ok)
	}
	assertGroupCalls(t, api, []string{"job-early"})
	assertTroubleshootCalls(t, api)
}

func TestPreviewGroupsOverlapFailureKeepsGroups(t *testing.T) {
	const earlyURI = "https://cdn.example/overlap-keep.png"
	api, result := previewMatchFixture(earlyURI)
	gate := newOverlapMatch(api, result, nil, errors.New("later failure"))
	srv := newDisabledPlanServer(t, api)
	srv.client = gate

	overlapMatchViews(t, srv, gate)
	third := srv.BuildPrintersView(context.Background())
	if strings.Contains(third.HTML, "Failed to match print jobs:") || strings.Contains(third.HTML, "later failure") {
		t.Fatalf("overlapping failure replaced the stored groups:\n%s", third.HTML)
	}
	if !strings.Contains(third.HTML, `data-status="ready"`) || !strings.Contains(third.HTML, earlyURI) {
		t.Fatalf("stored groups view = %s, want the pending job ready", third.HTML)
	}
	assertGroupCalls(t, api, []string{"job-early"}, []string{"job-early"})
}

func TestPreviewGroupsOverlapSuccessReplacesError(t *testing.T) {
	const earlyURI = "https://cdn.example/overlap-replace.png"
	api, result := previewMatchFixture(earlyURI)
	gate := newOverlapMatch(api, result, errors.New("match down"), nil)
	srv := newDisabledPlanServer(t, api)
	srv.client = gate

	first, _ := overlapMatchViews(t, srv, gate)
	if !strings.Contains(first.HTML, "Failed to match print jobs: match down") {
		t.Fatalf("first overlap view = %s, want the stored error", first.HTML)
	}
	third := srv.BuildPrintersView(context.Background())
	if strings.Contains(third.HTML, "Failed to match print jobs:") {
		t.Fatalf("later success left the stored error:\n%s", third.HTML)
	}
	if !strings.Contains(third.HTML, `data-status="ready"`) || !strings.Contains(third.HTML, earlyURI) {
		t.Fatalf("replaced view = %s, want the pending job ready", third.HTML)
	}
	assertGroupCalls(t, api, []string{"job-early"}, []string{"job-early"})
}

func previewMatchFixture(buildURI string) (*viewClient, printago.GroupMatchingResult) {
	api := newAssignedClient(readyPrinter("p-1", "One", true))
	api.jobs = []printago.PrintJob{previewJob("job-early", buildURI, 1)}
	result := printago.GroupMatchingResult{Groups: []printago.MatchGroup{
		matchedGroup("job-early", "p-1"),
	}}
	api.groupResult = result
	return api, result
}

// gatedMatch blocks inside GroupMatching so a test can cancel the caller or overlap two views.
type gatedMatch struct {
	*viewClient
	mu      sync.Mutex
	n       int
	started []chan struct{}
	release []chan struct{}
	errs    []error
	result  printago.GroupMatchingResult
}

func newOverlapMatch(api *viewClient, result printago.GroupMatchingResult, errs ...error) *gatedMatch {
	gate := &gatedMatch{
		viewClient: api,
		started:    make([]chan struct{}, len(errs)),
		release:    make([]chan struct{}, len(errs)),
		errs:       errs,
		result:     result,
	}
	for i := range errs {
		gate.started[i] = make(chan struct{})
		gate.release[i] = make(chan struct{})
	}
	return gate
}

func (g *gatedMatch) GroupMatching(ctx context.Context, ids []string) (printago.GroupMatchingResult, error) {
	_, _ = g.viewClient.GroupMatching(ctx, ids)
	g.mu.Lock()
	n := g.n
	g.n++
	g.mu.Unlock()
	if n >= len(g.release) {
		return printago.GroupMatchingResult{}, errors.New("unexpected group matching call")
	}
	close(g.started[n])
	<-g.release[n]
	if n < len(g.errs) && g.errs[n] != nil {
		return printago.GroupMatchingResult{}, g.errs[n]
	}
	if ctx.Err() != nil {
		return printago.GroupMatchingResult{}, ctx.Err()
	}
	return g.result, nil
}

func overlapMatchViews(t *testing.T, srv *Server, gate *gatedMatch) (printersView, printersView) {
	t.Helper()
	done0 := make(chan printersView, 1)
	done1 := make(chan printersView, 1)
	go func() { done0 <- srv.BuildPrintersView(context.Background()) }()
	<-gate.started[0]
	go func() { done1 <- srv.BuildPrintersView(context.Background()) }()
	<-gate.started[1]
	close(gate.release[0])
	first := <-done0
	close(gate.release[1])
	second := <-done1
	return first, second
}

const (
	readyToggleID = "abcdefghijklmnopqrstuvwx"
	readyRunID    = "rrrrrrrrrrrrrrrrrrrrrrrr"
)

func TestPrintersReadyToggle(t *testing.T) {
	api := newReadyToggleClient(t)
	srv := newPrintersServer(t, api)
	page := renderPrinters(t, srv)

	idle := articleByID(t, page, "printer-"+readyToggleID)
	status := articleStatus(t, idle)
	id, ready, tag := readyForm(t, idle, readyToggleID)
	if id != readyToggleID || ready != "on" || strings.Contains(tag, "checked") || strings.Contains(tag, "disabled") || strings.Contains(tag, "name=") {
		t.Fatalf("#ready-%s form id=%s ready=%s tag=%s, want hidden ready=on and an unchecked checkbox", readyToggleID, id, ready, tag)
	}
	if !strings.Contains(tag, `onchange="this.form.submit()"`) {
		t.Fatalf("#ready-%s = %s, want onchange to submit the form", readyToggleID, tag)
	}

	running := articleByID(t, page, "printer-"+readyRunID)
	assertReadyDisabled(t, running, readyRunID)
	runningTag := readyInput(t, running, readyRunID)
	if strings.Contains(runningTag, "onchange") {
		t.Fatalf("#ready-%s = %s, want no onchange", readyRunID, runningTag)
	}

	form := url.Values{"id": {id}, "ready": {ready}}
	assertReadyPostRefreshes(t, srv, api, form, true, func(rec *httptest.ResponseRecorder) {
		assertNoContent(t, rec)
	})
	calls := api.readyCallList()
	if len(calls) != 1 || calls[0].id != readyToggleID || !calls[0].ready {
		t.Fatalf("ConfirmPrinterReady = %+v, want %s ready", calls, readyToggleID)
	}
	assertAboutTenSecondsDuration(t, calls[0].limit, calls[0].limited)

	view := srv.BuildPrintersView(context.Background())
	idle = articleByID(t, view.HTML, "printer-"+readyToggleID)
	assertReadyToggle(t, idle, readyToggleID, true)
	if articleStatus(t, idle) != status {
		t.Fatalf("data-status = %s, want %s after ready=on", articleStatus(t, idle), status)
	}
	id, ready, tag = readyForm(t, idle, readyToggleID)
	if id != readyToggleID || ready != "off" || !strings.Contains(tag, "checked") {
		t.Fatalf("checked form id=%s ready=%s tag=%s, want ready=off", id, ready, tag)
	}

	rec := postPrinterReady(t, srv, url.Values{"id": {id}, "ready": {ready}}, true, nil)
	assertNoContent(t, rec)
	view = srv.BuildPrintersView(context.Background())
	idle = articleByID(t, view.HTML, "printer-"+readyToggleID)
	assertReadyToggle(t, idle, readyToggleID, false)
	if articleStatus(t, idle) != status {
		t.Fatalf("data-status = %s, want %s after ready=off", articleStatus(t, idle), status)
	}
	calls = api.readyCallList()
	if len(calls) != 2 || calls[1].id != readyToggleID || calls[1].ready {
		t.Fatalf("ConfirmPrinterReady = %+v, want a second call with ready false", calls)
	}
}

func TestPrintersReadyToggleRejected(t *testing.T) {
	t.Run("printago error", func(t *testing.T) {
		api := newReadyToggleClient(t)
		api.readyErr = errors.New("disk full")
		srv := newPrintersServer(t, api)
		page := renderPrinters(t, srv)
		idle := articleByID(t, page, "printer-"+readyToggleID)
		status := articleStatus(t, idle)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterReady(t, srv, url.Values{"id": {readyToggleID}, "ready": {"on"}}, true, obs)
		assertUnprocessable(t, rec, "Failed to update printer ready: disk full")
		obs.assertQuiet(t)
		calls := api.readyCallList()
		if len(calls) != 1 || calls[0].id != readyToggleID || !calls[0].ready {
			t.Fatalf("ConfirmPrinterReady = %+v, want one ready call", calls)
		}
		view := srv.BuildPrintersView(context.Background())
		idle = articleByID(t, view.HTML, "printer-"+readyToggleID)
		assertReadyToggle(t, idle, readyToggleID, false)
		if articleStatus(t, idle) != status {
			t.Fatalf("data-status = %s, want %s after a rejected update", articleStatus(t, idle), status)
		}
	})

	t.Run("invalid id", func(t *testing.T) {
		api := newReadyToggleClient(t)
		srv := newPrintersServer(t, api)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterReady(t, srv, url.Values{"id": {"nope"}, "ready": {"on"}}, true, obs)
		assertUnprocessable(t, rec, "invalid printer id")
		obs.assertQuiet(t)
		if calls := api.readyCallList(); len(calls) != 0 {
			t.Fatalf("ConfirmPrinterReady = %+v, want no call", calls)
		}
	})

	t.Run("invalid ready", func(t *testing.T) {
		api := newReadyToggleClient(t)
		srv := newPrintersServer(t, api)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterReady(t, srv, url.Values{"id": {readyToggleID}, "ready": {"maybe"}}, true, obs)
		assertUnprocessable(t, rec, "invalid ready value")
		obs.assertQuiet(t)
		if calls := api.readyCallList(); len(calls) != 0 {
			t.Fatalf("ConfirmPrinterReady = %+v, want no call", calls)
		}
	})

	t.Run("without header", func(t *testing.T) {
		api := newReadyToggleClient(t)
		srv := newPrintersServer(t, api)
		page := renderPrinters(t, srv)
		idle := articleByID(t, page, "printer-"+readyToggleID)
		id, ready, _ := readyForm(t, idle, readyToggleID)
		assertReadyPostRefreshes(t, srv, api, url.Values{"id": {id}, "ready": {ready}}, false, func(rec *httptest.ResponseRecorder) {
			assertSeeOther(t, rec, "/printers")
		})
		view := srv.BuildPrintersView(context.Background())
		assertReadyToggle(t, articleByID(t, view.HTML, "printer-"+readyToggleID), readyToggleID, true)

		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterReady(t, srv, url.Values{"id": {"nope"}, "ready": {"on"}}, false, obs)
		assertSeeOther(t, rec, "/printers?error=invalid%20printer%20id")
		obs.assertQuiet(t)
		if calls := api.readyCallList(); len(calls) != 1 {
			t.Fatalf("ConfirmPrinterReady = %+v, want the successful call only", calls)
		}
		followed := renderPrintersURL(t, srv, rec.Header().Get("Location"))
		assertBannerTexts(t, followed, "invalid printer id")
		live := outerElementByID(t, followed, "printers-live")
		if !strings.Contains(live, "invalid printer id") {
			t.Fatalf("query error is outside #printers-live:\n%s", followed)
		}
		if strings.Contains(srv.BuildPrintersView(context.Background()).HTML, "invalid printer id") {
			t.Fatal("query error leaked into BuildPrintersView")
		}
		again := renderPrinters(t, srv)
		if strings.Contains(again, `class="error"`) {
			t.Fatalf("query error persisted onto the next response:\n%s", again)
		}
	})

	t.Run("get", func(t *testing.T) {
		api := newReadyToggleClient(t)
		srv := newPrintersServer(t, api)
		rec := postRaw(t, srv, http.MethodGet, "/printers/ready", "", "", false)
		assertStatusText(t, rec, http.StatusMethodNotAllowed, "method not allowed")
		if calls := api.readyCallList(); len(calls) != 0 {
			t.Fatalf("ConfirmPrinterReady = %+v, want no call", calls)
		}
	})
}

func newReadyToggleClient(t *testing.T) *viewClient {
	t.Helper()
	if len(readyToggleID) != 24 || len(readyRunID) != 24 {
		t.Fatalf("ready fixture ids are %d and %d, want 24", len(readyToggleID), len(readyRunID))
	}
	jobID := "job-run"
	return &viewClient{
		printers: []printago.Printer{
			{ID: readyToggleID, Name: "Idle", IsOnline: true},
			{ID: readyRunID, Name: "Runner", IsOnline: true, PrintingJobID: &jobID},
		},
		activeJobs: []printago.PrintJob{{ID: jobID, Status: "printing"}},
	}
}

func readyForm(t *testing.T, article, id string) (hiddenID, ready, tag string) {
	t.Helper()
	marker := `id="ready-` + id + `"`
	i := strings.Index(article, marker)
	if i < 0 {
		t.Fatalf("#ready-%s missing:\n%s", id, article)
	}
	start := strings.LastIndex(article[:i], "<form")
	if start < 0 {
		t.Fatalf("#ready-%s has no form:\n%s", id, article)
	}
	end := strings.Index(article[start:], "</form>")
	if end < 0 {
		t.Fatalf("#ready-%s form is not closed:\n%s", id, article)
	}
	form := article[start : start+end+len("</form>")]
	if !strings.Contains(form, `method="POST"`) || !strings.Contains(form, `action="/printers/ready"`) {
		t.Fatalf("#ready-%s form = %s, want POST /printers/ready", id, form)
	}
	return hiddenInput(t, form, "id"), hiddenInput(t, form, "ready"), readyInput(t, article, id)
}

func hiddenInput(t *testing.T, form, name string) string {
	t.Helper()
	needle := `<input type="hidden" name="` + name + `" value="`
	i := strings.Index(form, needle)
	if i < 0 {
		t.Fatalf("hidden %s missing:\n%s", name, form)
	}
	rest := form[i+len(needle):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("hidden %s is not closed:\n%s", name, form)
	}
	return rest[:end]
}

func articleStatus(t *testing.T, article string) string {
	t.Helper()
	const marker = `data-status="`
	i := strings.Index(article, marker)
	if i < 0 {
		t.Fatalf("data-status missing:\n%s", article)
	}
	rest := article[i+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("data-status is not closed:\n%s", article)
	}
	return rest[:end]
}

type readyRefreshObs struct {
	mu        sync.Mutex
	committed bool
	early     bool
	block     bool
	calls     int
	ctx       context.Context
	started   chan struct{}
	release   chan struct{}
	// second receives when the refresh reads jobs for the printers view.
	// The queue view's read is the one that blocks in noteJobs.
	second chan struct{}
}

func armReadyRefresh(api *viewClient, srv *Server, block bool) *readyRefreshObs {
	NewHub(srv)
	obs := &readyRefreshObs{
		block:   block,
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
		second:  make(chan struct{}, 1),
	}
	api.setJobsHook(obs.noteJobs)
	return obs
}

func (o *readyRefreshObs) noteJobs(ctx context.Context) {
	o.mu.Lock()
	o.calls++
	n := o.calls
	if o.ctx != nil {
		o.mu.Unlock()
		if n == 2 {
			o.second <- struct{}{}
		}
		return
	}
	o.ctx = ctx
	if !o.committed {
		o.early = true
	}
	block := o.block
	o.mu.Unlock()
	o.started <- struct{}{}
	if block {
		<-o.release
	}
}

func (o *readyRefreshObs) markCommitted() {
	o.mu.Lock()
	o.committed = true
	o.mu.Unlock()
}

func (o *readyRefreshObs) assertQuiet(t *testing.T) {
	t.Helper()
	select {
	case <-o.started:
		t.Fatal("rejection called Hub.Refresh")
	case <-time.After(200 * time.Millisecond):
	}
}

type commitWriter struct {
	http.ResponseWriter
	onCommit func()
	once     sync.Once
}

func (w *commitWriter) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if w.onCommit != nil {
		w.once.Do(w.onCommit)
	}
}

func postPrinterReady(t *testing.T, srv *Server, form url.Values, inline bool, obs *readyRefreshObs) *httptest.ResponseRecorder {
	t.Helper()
	return postPrinterAction(t, srv, "/printers/ready", form, inline, obs)
}

func assertReadyPostRefreshes(t *testing.T, srv *Server, api *viewClient, form url.Values, inline bool, want func(*httptest.ResponseRecorder)) {
	t.Helper()
	assertPrinterPostRefreshes(t, srv, api, "/printers/ready", form, inline, want)
}

func assertAboutTenSeconds(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("context has no deadline")
	}
	assertAboutTenSecondsDuration(t, time.Until(deadline), true)
}

func assertAboutTenSecondsDuration(t *testing.T, remaining time.Duration, limited bool) {
	t.Helper()
	if !limited || remaining < 9*time.Second || remaining > 10*time.Second {
		t.Fatalf("deadline remaining = %s (set %v), want 10s", remaining, limited)
	}
}

func renderPrintersURL(t *testing.T, srv *Server, rawURL string) string {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, body:\n%s", rawURL, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

const panelJobID = "aaaaaaaaaaaaaaaaaaaaaaaa"

type printerJobRoute struct {
	path      string
	start     string
	wantBadge string
	failText  string
	calls     func(*viewClient) []jobPostCall
	setErr    func(*viewClient, error)
}

func TestPrintersPauseJob(t *testing.T) {
	testPrinterJobRoute(t, printerJobRoute{
		path:      "/printers/jobs/pause",
		start:     "printing",
		wantBadge: "Paused",
		failText:  "Failed to pause print: ",
		calls:     func(api *viewClient) []jobPostCall { return api.pauseCallList() },
		setErr:    func(api *viewClient, err error) { api.pauseErr = err },
	})
}

func TestPrintersResumeJob(t *testing.T) {
	testPrinterJobRoute(t, printerJobRoute{
		path:     "/printers/jobs/resume",
		start:    "paused",
		failText: "Failed to resume print: ",
		calls:    func(api *viewClient) []jobPostCall { return api.resumeCallList() },
		setErr:   func(api *viewClient, err error) { api.resumeErr = err },
	})
}

func TestPrintersCancelFromPanel(t *testing.T) {
	testPrinterJobRoute(t, printerJobRoute{
		path:     "/printers/jobs/cancel",
		start:    "printing",
		failText: "Failed to cancel print: ",
		calls:    func(api *viewClient) []jobPostCall { return api.cancelCallList() },
		setErr:   func(api *viewClient, err error) { api.cancelErr = err },
	})
}

func testPrinterJobRoute(t *testing.T, route printerJobRoute) {
	t.Helper()
	startBadge := panelBadgeWord(t, route.start)

	t.Run("inline", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		assertPanelBadge(t, srv, startBadge)
		assertPrinterJobRefreshes(t, srv, api, route.path, true, func(rec *httptest.ResponseRecorder) {
			assertNoContent(t, rec)
		})
		assertJobPostCall(t, route.calls(api), panelJobID)
		word := startBadge
		if route.wantBadge != "" {
			word = route.wantBadge
		}
		assertPanelBadge(t, srv, word)
	})

	t.Run("without header", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		assertPrinterJobRefreshes(t, srv, api, route.path, false, func(rec *httptest.ResponseRecorder) {
			assertSeeOther(t, rec, "/printers")
		})
		assertJobPostCall(t, route.calls(api), panelJobID)
		word := startBadge
		if route.wantBadge != "" {
			word = route.wantBadge
		}
		assertPanelBadge(t, srv, word)
	})

	t.Run("printago error", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		route.setErr(api, errors.New("disk full"))
		assertPanelBadge(t, srv, startBadge)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, route.path, url.Values{"id": {panelJobID}}, true, obs)
		assertUnprocessable(t, rec, route.failText+"disk full")
		obs.assertQuiet(t)
		assertJobPostCall(t, route.calls(api), panelJobID)
		assertPanelBadge(t, srv, startBadge)
	})

	t.Run("printago error without header", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		route.setErr(api, errors.New("disk full"))
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, route.path, url.Values{"id": {panelJobID}}, false, obs)
		assertSeeOther(t, rec, printersErrorLocation(route.failText+"disk full"))
		obs.assertQuiet(t)
		assertJobPostCall(t, route.calls(api), panelJobID)
		assertPanelBadge(t, srv, startBadge)
	})

	t.Run("invalid id", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, route.path, url.Values{"id": {"nope"}}, true, obs)
		assertUnprocessable(t, rec, "invalid job id")
		obs.assertQuiet(t)
		if calls := route.calls(api); len(calls) != 0 {
			t.Fatalf("job post = %+v, want no call", calls)
		}
		assertPanelBadge(t, srv, startBadge)
	})

	t.Run("invalid id without header", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, route.path, url.Values{"id": {"nope"}}, false, obs)
		assertSeeOther(t, rec, "/printers?error=invalid%20job%20id")
		obs.assertQuiet(t)
		if calls := route.calls(api); len(calls) != 0 {
			t.Fatalf("job post = %+v, want no call", calls)
		}
		assertPanelBadge(t, srv, startBadge)
	})

	t.Run("transport", func(t *testing.T) {
		api, srv := newPanelJobServer(t, route.start)
		for _, inline := range []bool{false, true} {
			rec := postRaw(t, srv, http.MethodGet, route.path, "", "", inline)
			assertStatusText(t, rec, http.StatusMethodNotAllowed, "method not allowed")
			rec = postRaw(t, srv, http.MethodPost, route.path, strings.Repeat("x", 1025), "application/x-www-form-urlencoded", inline)
			assertStatusText(t, rec, http.StatusBadRequest, "bad request")
			rec = postRaw(t, srv, http.MethodPost, route.path, "id=%zz", "application/x-www-form-urlencoded", inline)
			assertStatusText(t, rec, http.StatusBadRequest, "bad request")
		}
		if calls := route.calls(api); len(calls) != 0 {
			t.Fatalf("job post = %+v, want no call", calls)
		}
		assertPanelBadge(t, srv, startBadge)
	})
}

func panelBadgeWord(t *testing.T, status string) string {
	t.Helper()
	switch status {
	case "printing":
		return "Printing"
	case "paused":
		return "Paused"
	case "sending-to-printer":
		return "Sending"
	default:
		t.Fatalf("status %q", status)
		return ""
	}
}

func printersErrorLocation(text string) string {
	return "/printers?error=" + strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

func newPanelJobServer(t *testing.T, status string) (*viewClient, *Server) {
	t.Helper()
	jobID := panelJobID
	api := &viewClient{
		printers: []printago.Printer{{
			ID:            "p-run",
			Name:          "Runner",
			IsOnline:      true,
			PrintingJobID: &jobID,
		}},
		activeJobs: []printago.PrintJob{{
			ID:     jobID,
			Status: status,
		}},
	}
	return api, newPrintersServer(t, api)
}

func assertPanelBadge(t *testing.T, srv *Server, word string) {
	t.Helper()
	assertPrinterBadge(t, renderPrinters(t, srv), "p-run", "Runner", word, "running")
}

func assertJobPostCall(t *testing.T, calls []jobPostCall, id string) {
	t.Helper()
	if len(calls) != 1 || calls[0].id != id {
		t.Fatalf("job post = %+v, want one call for %s", calls, id)
	}
	assertAboutTenSecondsDuration(t, calls[0].limit, calls[0].limited)
}

func postPrinterAction(t *testing.T, srv *Server, path string, form url.Values, inline bool, obs *readyRefreshObs) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if inline {
		req.Header.Set("X-Buddy-Inline", "1")
	}
	rec := httptest.NewRecorder()
	var w http.ResponseWriter = rec
	if obs != nil {
		w = &commitWriter{ResponseWriter: rec, onCommit: func() {
			obs.markCommitted()
			cancel()
		}}
	}
	srv.routes().ServeHTTP(w, req)
	return rec
}

func assertPrinterJobRefreshes(t *testing.T, srv *Server, api *viewClient, path string, inline bool, want func(*httptest.ResponseRecorder)) {
	t.Helper()
	assertPrinterPostRefreshes(t, srv, api, path, url.Values{"id": {panelJobID}}, inline, want)
}

func assertPrinterPostRefreshes(t *testing.T, srv *Server, api *viewClient, path string, form url.Values, inline bool, want func(*httptest.ResponseRecorder)) {
	t.Helper()
	obs := armReadyRefresh(api, srv, true)
	var once sync.Once
	release := func() { once.Do(func() { close(obs.release) }) }
	t.Cleanup(release)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- postPrinterAction(t, srv, path, form, inline, obs)
	}()
	select {
	case <-obs.started:
	case <-time.After(2 * time.Second):
		t.Fatal("successful post did not call Hub.Refresh")
	}
	select {
	case rec := <-done:
		want(rec)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("handler waited for Hub.Refresh")
	}
	obs.mu.Lock()
	early := obs.early
	ctx := obs.ctx
	obs.mu.Unlock()
	if early {
		t.Fatal("Hub.Refresh ran before the response status was written")
	}
	assertAboutTenSeconds(t, ctx)
	if err := ctx.Err(); err != nil {
		t.Fatalf("refresh context = %v, want a live background context", err)
	}
	release()
	select {
	case <-obs.second:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not read print jobs for the printers view")
	}
}

func TestPrintersCommand(t *testing.T) {
	for _, command := range []struct {
		name     string
		failText string
	}{
		{name: "pause", failText: "Failed to pause printer: "},
		{name: "resume", failText: "Failed to resume printer: "},
		{name: "stop", failText: "Failed to stop printer: "},
	} {
		t.Run(command.name, func(t *testing.T) {
			testPrinterCommand(t, command.name, command.failText)
		})
	}

	t.Run("invalid command", func(t *testing.T) {
		for _, command := range []string{"light", ""} {
			name := command
			if name == "" {
				name = "empty"
			}
			t.Run(name, func(t *testing.T) {
				testRejectedPrinterPost(t, "/printers/command", url.Values{
					"id":      {panelJobID},
					"command": {command},
				}, "invalid printer command")
			})
		}
	})

	t.Run("invalid id", func(t *testing.T) {
		testRejectedPrinterPost(t, "/printers/command", url.Values{
			"id":      {"nope"},
			"command": {"pause"},
		}, "invalid printer id")
	})

	t.Run("transport", func(t *testing.T) {
		testPrinterPostTransport(t, "/printers/command")
	})
}

func testPrinterCommand(t *testing.T, command, failText string) {
	t.Helper()
	form := url.Values{"id": {panelJobID}, "command": {command}}

	t.Run("inline", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		assertIdlePrinter(t, srv)
		assertPrinterPostRefreshes(t, srv, api, "/printers/command", form, true, func(rec *httptest.ResponseRecorder) {
			assertNoContent(t, rec)
		})
		assertPrinterCommandCall(t, api.commandCallList(), panelJobID, command)
		assertNoChamberLight(t, api)
		assertIdlePrinter(t, srv)
	})

	t.Run("without header", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		assertPrinterPostRefreshes(t, srv, api, "/printers/command", form, false, func(rec *httptest.ResponseRecorder) {
			assertSeeOther(t, rec, "/printers")
		})
		assertPrinterCommandCall(t, api.commandCallList(), panelJobID, command)
		assertNoChamberLight(t, api)
		assertIdlePrinter(t, srv)
	})

	t.Run("printago error", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		api.commandErr = errors.New("disk full")
		assertIdlePrinter(t, srv)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/command", form, true, obs)
		assertUnprocessable(t, rec, failText+"disk full")
		obs.assertQuiet(t)
		assertPrinterCommandCall(t, api.commandCallList(), panelJobID, command)
		assertIdlePrinter(t, srv)
	})

	t.Run("printago error without header", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		api.commandErr = errors.New("disk full")
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/command", form, false, obs)
		assertSeeOther(t, rec, printersErrorLocation(failText+"disk full"))
		obs.assertQuiet(t)
		assertPrinterCommandCall(t, api.commandCallList(), panelJobID, command)
		assertIdlePrinter(t, srv)
	})
}

func TestPrintersChamberLight(t *testing.T) {
	for _, state := range []struct {
		name string
		on   bool
	}{
		{name: "on", on: true},
		{name: "off", on: false},
	} {
		t.Run(state.name, func(t *testing.T) {
			testChamberLight(t, state.name, state.on)
		})
	}

	t.Run("invalid light", func(t *testing.T) {
		for _, light := range []string{"work", ""} {
			name := light
			if name == "" {
				name = "empty"
			}
			t.Run(name, func(t *testing.T) {
				testRejectedPrinterPost(t, "/printers/light", url.Values{
					"id":    {panelJobID},
					"light": {light},
					"state": {"on"},
				}, "invalid light")
			})
		}
	})

	t.Run("invalid light state", func(t *testing.T) {
		for _, state := range []string{"", "bright"} {
			name := state
			if name == "" {
				name = "empty"
			}
			t.Run(name, func(t *testing.T) {
				testRejectedPrinterPost(t, "/printers/light", url.Values{
					"id":    {panelJobID},
					"light": {"chamber"},
					"state": {state},
				}, "invalid light state")
			})
		}
	})

	t.Run("invalid id", func(t *testing.T) {
		testRejectedPrinterPost(t, "/printers/light", url.Values{
			"id":    {"nope"},
			"light": {"chamber"},
			"state": {"on"},
		}, "invalid printer id")
	})

	t.Run("transport", func(t *testing.T) {
		testPrinterPostTransport(t, "/printers/light")
	})
}

func TestPrintersChamberLightHold(t *testing.T) {
	t.Run("echo", func(t *testing.T) {
		_, srv := newPanelPrinterServer(t)
		setChamberStat(srv, 1, "off")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)

		rec := postChamberLight(t, srv, panelJobID, "on")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		setChamberStat(srv, 1, "")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
		setChamberStat(srv, 1, "bright")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
		setChamberStat(srv, 1, "off")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		setChamberStat(srv, 1, "on")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
		setChamberStat(srv, 1, "off")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		setChamberStat(srv, 2, "on")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
		setChamberStat(srv, 3, "off")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)
		setChamberStat(srv, 4, "bright")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)
		setChamberStat(srv, 5, "on")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
	})

	t.Run("rejected", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		setChamberStat(srv, 1, "off")
		api.lightErr = errors.New("disk full")
		rec := postChamberLight(t, srv, panelJobID, "on")
		assertUnprocessable(t, rec, "Failed to set chamber light: disk full")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)

		api.lightErr = nil
		rec = postChamberLight(t, srv, panelJobID, "on")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		api.lightErr = errors.New("disk full")
		rec = postChamberLight(t, srv, panelJobID, "off")
		assertUnprocessable(t, rec, "Failed to set chamber light: disk full")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
	})

	t.Run("replaces", func(t *testing.T) {
		_, srv := newPanelPrinterServer(t)
		setChamberStat(srv, 1, "off")
		rec := postChamberLight(t, srv, panelJobID, "on")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		setChamberStat(srv, 2, "on")
		rec = postChamberLight(t, srv, panelJobID, "off")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)

		setChamberStat(srv, 3, "off")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)
		setChamberStat(srv, 4, "on")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)
	})

	t.Run("off then newer on", func(t *testing.T) {
		_, srv := newPanelPrinterServer(t)
		setChamberStat(srv, 4, "off")
		rec := postChamberLight(t, srv, panelJobID, "on")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, true)

		setChamberStat(srv, 4, "off")
		rec = postChamberLight(t, srv, panelJobID, "off")
		assertNoContent(t, rec)
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)

		setChamberStat(srv, 5, "on")
		assertChamberCheckbox(t, renderPrinters(t, srv), panelJobID, false)
	})
}

func setChamberStat(srv *Server, sequence uint64, light string) {
	srv.SetPrinterStats(func() map[string]realtime.PrinterStat {
		return map[string]realtime.PrinterStat{
			panelJobID: {Sequence: sequence, ChamberLight: light},
		}
	})
}

func postChamberLight(t *testing.T, srv *Server, id, state string) *httptest.ResponseRecorder {
	t.Helper()
	return postPrinterAction(t, srv, "/printers/light", url.Values{
		"id":    {id},
		"light": {"chamber"},
		"state": {state},
	}, true, nil)
}

func assertChamberCheckbox(t *testing.T, page, id string, checked bool) {
	t.Helper()
	frag := panelTemplate(t, page, id)
	form := formAroundID(t, frag, "light-chamber")
	open := form[:strings.Index(form, ">")+1]
	if !strings.Contains(open, `method="POST"`) || !strings.Contains(open, `action="/printers/light"`) {
		t.Fatalf("#light-chamber form = %s, want POST /printers/light", open)
	}
	if got := hiddenInput(t, form, "id"); got != id {
		t.Fatalf("#light-chamber id = %s, want %s", got, id)
	}
	if got := hiddenInput(t, form, "light"); got != "chamber" {
		t.Fatalf("#light-chamber light = %s, want chamber", got)
	}
	wantState := "on"
	if checked {
		wantState = "off"
	}
	if got := hiddenInput(t, form, "state"); got != wantState {
		t.Fatalf("#light-chamber state = %s, want %s", got, wantState)
	}
	if !strings.Contains(form, ">Chamber<input") {
		t.Fatalf("#light-chamber is not labeled Chamber:\n%s", form)
	}
	tag := openTagAtID(t, form, "light-chamber")
	if !strings.Contains(tag, `type="checkbox"`) {
		t.Fatalf("#light-chamber = %s, want a checkbox", tag)
	}
	if strings.Contains(tag, "checked") != checked {
		t.Fatalf("#light-chamber checked = %v, want %v: %s", strings.Contains(tag, "checked"), checked, tag)
	}
}

func testChamberLight(t *testing.T, state string, on bool) {
	t.Helper()
	form := url.Values{
		"id":    {panelJobID},
		"light": {"chamber"},
		"state": {state},
	}

	t.Run("inline", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		assertIdlePrinter(t, srv)
		assertPrinterPostRefreshes(t, srv, api, "/printers/light", form, true, func(rec *httptest.ResponseRecorder) {
			assertNoContent(t, rec)
		})
		assertChamberLightCall(t, api.lightCallList(), panelJobID, on)
		assertNoPrinterCommand(t, api)
		assertIdlePrinter(t, srv)
	})

	t.Run("without header", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		assertPrinterPostRefreshes(t, srv, api, "/printers/light", form, false, func(rec *httptest.ResponseRecorder) {
			assertSeeOther(t, rec, "/printers")
		})
		assertChamberLightCall(t, api.lightCallList(), panelJobID, on)
		assertNoPrinterCommand(t, api)
		assertIdlePrinter(t, srv)
	})

	t.Run("printago error", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		api.lightErr = errors.New("disk full")
		assertIdlePrinter(t, srv)
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/light", form, true, obs)
		assertUnprocessable(t, rec, "Failed to set chamber light: disk full")
		obs.assertQuiet(t)
		assertChamberLightCall(t, api.lightCallList(), panelJobID, on)
		assertIdlePrinter(t, srv)
	})

	t.Run("printago error without header", func(t *testing.T) {
		api, srv := newPanelPrinterServer(t)
		api.lightErr = errors.New("disk full")
		obs := armReadyRefresh(api, srv, false)
		rec := postPrinterAction(t, srv, "/printers/light", form, false, obs)
		assertSeeOther(t, rec, printersErrorLocation("Failed to set chamber light: disk full"))
		obs.assertQuiet(t)
		assertChamberLightCall(t, api.lightCallList(), panelJobID, on)
		assertIdlePrinter(t, srv)
	})
}

func testRejectedPrinterPost(t *testing.T, path string, form url.Values, errorText string) {
	t.Helper()
	for _, inline := range []bool{true, false} {
		name := "inline"
		if !inline {
			name = "without header"
		}
		t.Run(name, func(t *testing.T) {
			api, srv := newPanelPrinterServer(t)
			obs := armReadyRefresh(api, srv, false)
			rec := postPrinterAction(t, srv, path, form, inline, obs)
			if inline {
				assertUnprocessable(t, rec, errorText)
			} else {
				assertSeeOther(t, rec, printersErrorLocation(errorText))
			}
			obs.assertQuiet(t)
			assertNoPrinterControl(t, api)
			assertIdlePrinter(t, srv)
		})
	}
}

func testPrinterPostTransport(t *testing.T, path string) {
	t.Helper()
	api, srv := newPanelPrinterServer(t)
	for _, inline := range []bool{false, true} {
		rec := postRaw(t, srv, http.MethodGet, path, "", "", inline)
		assertStatusText(t, rec, http.StatusMethodNotAllowed, "method not allowed")
		rec = postRaw(t, srv, http.MethodPost, path, strings.Repeat("x", 1025), "application/x-www-form-urlencoded", inline)
		assertStatusText(t, rec, http.StatusBadRequest, "bad request")
		rec = postRaw(t, srv, http.MethodPost, path, "id=%zz", "application/x-www-form-urlencoded", inline)
		assertStatusText(t, rec, http.StatusBadRequest, "bad request")
	}
	assertNoPrinterControl(t, api)
	assertIdlePrinter(t, srv)
}

func newPanelPrinterServer(t *testing.T) (*viewClient, *Server) {
	t.Helper()
	api := &viewClient{printers: []printago.Printer{{
		ID:       panelJobID,
		Name:     "Idle",
		IsOnline: true,
	}}}
	return api, newPrintersServer(t, api)
}

func assertIdlePrinter(t *testing.T, srv *Server) {
	t.Helper()
	assertPrinterBadge(t, renderPrinters(t, srv), panelJobID, "Idle", "Unmatched", "unmatched")
}

func assertPrinterCommandCall(t *testing.T, calls []printerCommandCall, id, command string) {
	t.Helper()
	if len(calls) != 1 || calls[0].id != id || calls[0].command != command {
		t.Fatalf("printer command = %+v, want one %s for %s", calls, command, id)
	}
	assertAboutTenSecondsDuration(t, calls[0].limit, calls[0].limited)
}

func assertChamberLightCall(t *testing.T, calls []chamberLightCall, id string, on bool) {
	t.Helper()
	if len(calls) != 1 || calls[0].id != id || calls[0].on != on {
		t.Fatalf("chamber light = %+v, want one call for %s on=%v", calls, id, on)
	}
	assertAboutTenSecondsDuration(t, calls[0].limit, calls[0].limited)
}

func assertNoPrinterCommand(t *testing.T, api *viewClient) {
	t.Helper()
	if calls := api.commandCallList(); len(calls) != 0 {
		t.Fatalf("printer command = %+v, want no call", calls)
	}
}

func assertNoChamberLight(t *testing.T, api *viewClient) {
	t.Helper()
	if calls := api.lightCallList(); len(calls) != 0 {
		t.Fatalf("chamber light = %+v, want no call", calls)
	}
}

func assertNoPrinterControl(t *testing.T, api *viewClient) {
	t.Helper()
	assertNoPrinterCommand(t, api)
	assertNoChamberLight(t, api)
}

func TestIndexOpensPrinters(t *testing.T) {
	srv := newViewServer(t, &viewClient{}, nil)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusFound)
	}
	if loc := rec.Header().Get("Location"); loc != "/printers" {
		t.Fatalf("Location = %q, want /printers", loc)
	}
}

func TestQueuePageNavListsPrintersFirst(t *testing.T) {
	srv := newViewServer(t, &viewClient{}, nil)
	page := renderQueue(t, srv)
	assertPrintersNav(t, page, false)
	tag := bodyOpenTag(t, page)
	if !strings.Contains(tag, `data-live-page="queue"`) || !strings.Contains(tag, `data-live-root="queue-live"`) {
		t.Fatalf("body = %s, want data-live-page queue and data-live-root queue-live", tag)
	}
	if !strings.Contains(page, "/live?page=queue") {
		t.Fatalf("GET /queue does not open /live?page=queue:\n%s", page)
	}
}

func assertPrintersChrome(t *testing.T, pageHTML string, printersActive bool) {
	t.Helper()
	if !strings.Contains(pageHTML, "<h1>Printers</h1>") {
		t.Fatalf("heading missing:\n%s", pageHTML)
	}
	assertPrintersNav(t, pageHTML, printersActive)
	tag := bodyOpenTag(t, pageHTML)
	if !strings.Contains(tag, `data-live-page="printers"`) || !strings.Contains(tag, `data-live-root="printers-live"`) {
		t.Fatalf("body = %s, want data-live-page printers and data-live-root printers-live", tag)
	}
	if strings.Contains(pageHTML, `id="last-refresh"`) {
		t.Fatalf("#last-refresh still present:\n%s", pageHTML)
	}
	scriptAt := strings.LastIndex(pageHTML, "<script>")
	if scriptAt < 0 {
		t.Fatalf("script missing:\n%s", pageHTML)
	}
	if strings.Contains(pageHTML[scriptAt:], "location.reload") {
		t.Fatalf("script source contains location.reload:\n%s", pageHTML[scriptAt:])
	}
	outerElementByID(t, pageHTML, "printers-live")
	assertPrintersStatus(t, pageHTML, "")
}

func assertPrintersNav(t *testing.T, pageHTML string, printersActive bool) {
	t.Helper()
	nav := navSection(t, pageHTML)
	first := anchorAt(t, nav, 0)
	second := anchorAt(t, nav, 1)
	if !strings.Contains(first, `id="nav-printers"`) || !strings.Contains(first, `href="/printers"`) || !strings.Contains(first, ">Printers</a>") {
		t.Fatalf("first nav link = %s, want #nav-printers Printers", first)
	}
	if strings.Contains(first, `class="active"`) != printersActive {
		t.Fatalf("nav-printers active = %v, want %v:\n%s", strings.Contains(first, `class="active"`), printersActive, first)
	}
	if !strings.Contains(second, `href="/queue"`) || !strings.Contains(second, ">Print Queue</a>") {
		t.Fatalf("second nav link = %s, want Print Queue", second)
	}
	if printersActive && strings.Contains(second, `class="active"`) {
		t.Fatalf("Print Queue is active on the printers page:\n%s", second)
	}
	if !printersActive && !strings.Contains(second, `class="active"`) {
		t.Fatalf("Print Queue is not active on the queue page:\n%s", second)
	}
}

func assertPrintersStatus(t *testing.T, pageHTML, text string) {
	t.Helper()
	const live = `<span id="live-status">Connecting…</span>`
	i := strings.Index(pageHTML, live)
	if i < 0 {
		t.Fatalf("#live-status missing:\n%s", pageHTML)
	}
	after := strings.TrimLeft(pageHTML[i+len(live):], " \t\r\n")
	want := `<span id="data-status">` + html.EscapeString(text) + `</span>`
	if !strings.HasPrefix(after, want) {
		shown := after
		if len(shown) > 120 {
			shown = shown[:120]
		}
		t.Fatalf("markup after #live-status = %q, want prefix %q", shown, want)
	}
	liveRegion := outerElementByID(t, pageHTML, "printers-live")
	if strings.Contains(liveRegion, `id="live-status"`) || strings.Contains(liveRegion, `id="data-status"`) {
		t.Fatalf("#live-status or #data-status is inside #printers-live:\n%s", liveRegion)
	}
}

func assertPrinterOrder(t *testing.T, pageHTML string, ids ...string) {
	t.Helper()
	prev := -1
	for _, id := range ids {
		at := strings.Index(pageHTML, `id="`+id+`"`)
		if at < 0 || at < prev {
			t.Fatalf("%s is out of order in:\n%s", id, pageHTML)
		}
		prev = at
	}
}

func assertPrinterName(t *testing.T, pageHTML, id, name string) {
	t.Helper()
	article := articleByID(t, pageHTML, id)
	if !printerArticleClass(article) || !strings.Contains(article, `class="printer-name"`) {
		t.Fatalf("%s = %s, want article.printer with .printer-name", id, article)
	}
	if !strings.Contains(article, ">"+html.EscapeString(name)+"<") {
		t.Fatalf("%s name = %s, want %s", id, article, name)
	}
}

func renderPrinters(t *testing.T, srv *Server) string {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/printers", nil)
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /printers status = %d, body:\n%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func bodyOpenTag(t *testing.T, pageHTML string) string {
	t.Helper()
	i := strings.Index(pageHTML, "<body")
	if i < 0 {
		t.Fatalf("body missing:\n%s", pageHTML)
	}
	end := strings.Index(pageHTML[i:], ">")
	if end < 0 {
		t.Fatalf("body tag is not closed:\n%s", pageHTML)
	}
	return pageHTML[i : i+end+1]
}

func navSection(t *testing.T, pageHTML string) string {
	t.Helper()
	start := strings.Index(pageHTML, "<nav>")
	end := strings.Index(pageHTML, "</nav>")
	if start < 0 || end < start {
		t.Fatalf("nav missing:\n%s", pageHTML)
	}
	return pageHTML[start:end]
}

func anchorAt(t *testing.T, nav string, n int) string {
	t.Helper()
	rest := nav
	for i := 0; i <= n; i++ {
		start := strings.Index(rest, "<a ")
		if start < 0 {
			t.Fatalf("anchor %d missing:\n%s", n, nav)
		}
		rest = rest[start:]
		end := strings.Index(rest, "</a>")
		if end < 0 {
			t.Fatalf("anchor %d is not closed:\n%s", n, nav)
		}
		if i == n {
			return rest[:end+len("</a>")]
		}
		rest = rest[end+len("</a>"):]
	}
	return ""
}

func articleByID(t *testing.T, pageHTML, id string) string {
	t.Helper()
	marker := `id="` + id + `"`
	i := strings.Index(pageHTML, marker)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", marker, pageHTML)
	}
	start := strings.LastIndex(pageHTML[:i], "<article")
	if start < 0 {
		t.Fatalf("%s is not on an article:\n%s", marker, pageHTML)
	}
	endRel := strings.Index(pageHTML[i:], "</article>")
	if endRel < 0 {
		t.Fatalf("%s article is not closed:\n%s", marker, pageHTML)
	}
	return pageHTML[start : i+endRel+len("</article>")]
}

func newPrintersServer(t *testing.T, api *viewClient) *Server {
	t.Helper()
	return newPrintersPlanServer(t, api, nil)
}

func newPrintersPlanServer(t *testing.T, api *viewClient, plan *smartqueue.Plan) *Server {
	t.Helper()
	srv := newViewServer(t, api, plan)
	srv.SetDataStatus(func() string { return "" })
	return srv
}

func readyPrinter(id, name string, confirmed bool) printago.Printer {
	return printago.Printer{ID: id, Name: name, IsOnline: true, ConfirmedReady: confirmed}
}

func pendingPreviewJob(id, buildURI, partURI string) printago.PrintJob {
	partID := "part-next"
	return printago.PrintJob{
		ID:                id,
		Status:            "pending",
		QueueOrder:        1,
		PartID:            &partID,
		BuildThumbnailURI: uriPtr(buildURI),
		ThumbnailURI:      uriPtr(partURI),
	}
}

type planAssignment struct {
	jobID     string
	printerID string
}

func row(jobID, printerID string) planAssignment {
	return planAssignment{jobID: jobID, printerID: printerID}
}

func assignedPlan(rows ...planAssignment) *smartqueue.Plan {
	plan := &smartqueue.Plan{
		Enabled: true,
		Rows:    make(map[string]smartqueue.Row, len(rows)),
	}
	for _, assignment := range rows {
		plan.Rows[assignment.jobID] = smartqueue.Row{
			PrinterID: assignment.printerID,
			Status:    smartqueue.StatusAssigned,
		}
	}
	return plan
}

func newAssignedClient(printers ...printago.Printer) *viewClient {
	color := "#CC0000FF"
	return &viewClient{
		printers: printers,
		materials: []printago.Material{{
			ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{
			ID: "var-crimson", MaterialID: "mat-pla", Name: "Crimson", Color: &color,
		}},
		partAssignments: []printago.PartMaterialAssignment{{
			ID: "a-next", PartID: "part-next", MaterialID: "mat-pla", VariantID: "var-crimson", Index: 0,
		}},
	}
}

func runningJob(status, buildURI, partURI string) printago.PrintJob {
	partID := "part-run"
	return printago.PrintJob{
		ID:                "job-run",
		Status:            status,
		PartID:            &partID,
		BuildThumbnailURI: uriPtr(buildURI),
		ThumbnailURI:      uriPtr(partURI),
	}
}

func uriPtr(uri string) *string {
	if uri == "" {
		return nil
	}
	return &uri
}

func newRunningClient(job printago.PrintJob, sample *printago.PrintTelemetry) *viewClient {
	color := "#CC0000FF"
	jobID := job.ID
	api := &viewClient{
		printers: []printago.Printer{{
			ID:            "p-run",
			Name:          "Runner",
			IsOnline:      true,
			PrintingJobID: &jobID,
		}},
		activeJobs: []printago.PrintJob{job},
		materials: []printago.Material{{
			ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{
			ID: "var-crimson", MaterialID: "mat-pla", Name: "Crimson", Color: &color,
		}},
		partAssignments: []printago.PartMaterialAssignment{{
			ID: "a1", PartID: "part-run", MaterialID: "mat-pla", VariantID: "var-crimson", Index: 0,
		}},
	}
	if sample != nil {
		api.telemetry = map[string]printago.PrintTelemetry{job.ID: *sample}
	}
	return api
}

func float64Ptr(v float64) *float64 { return &v }

func assertRunningBlock(t *testing.T, pageHTML, id string) string {
	t.Helper()
	article := articleByID(t, pageHTML, "printer-"+id)
	if !strings.Contains(article, `class="printer status-running"`) || !strings.Contains(article, `data-status="running"`) {
		t.Fatalf("#printer-%s = %s, want data-status running and class status-running", id, article)
	}
	assertRunningBackground(t, pageHTML)
	assertReadyDisabled(t, article, id)
	return article
}

func assertRunningBackground(t *testing.T, pageHTML string) {
	t.Helper()
	i := strings.Index(pageHTML, "status-running")
	if i < 0 {
		t.Fatalf("status-running missing:\n%s", pageHTML)
	}
	styleStart := strings.LastIndex(pageHTML[:i], "<style>")
	styleEnd := strings.Index(pageHTML[i:], "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("status-running is outside a stylesheet:\n%s", pageHTML)
	}
	block := pageHTML[styleStart : i+styleEnd]
	if !strings.Contains(block, "#2563eb") || strings.Contains(block, "nav a.active") {
		t.Fatalf("running stylesheet = %s, want background #2563eb", block)
	}
}

func assertReadyDisabled(t *testing.T, article, id string) {
	t.Helper()
	marker := `id="ready-` + id + `"`
	i := strings.Index(article, marker)
	if i < 0 {
		t.Fatalf("#ready-%s missing:\n%s", id, article)
	}
	start := strings.LastIndex(article[:i], "<input")
	if start < 0 {
		t.Fatalf("#ready-%s is not an input:\n%s", id, article)
	}
	end := strings.Index(article[start:], ">")
	if end < 0 {
		t.Fatalf("#ready-%s tag is not closed:\n%s", id, article)
	}
	tag := article[start : start+end+1]
	if !strings.Contains(tag, `type="checkbox"`) || !strings.Contains(tag, "disabled") {
		t.Fatalf("#ready-%s = %s, want a disabled checkbox", id, tag)
	}
}

func assertFilamentChip(t *testing.T, article string) {
	t.Helper()
	if !strings.Contains(article, `class="material-list"`) || !strings.Contains(article, `class="filament-chip"`) || !strings.Contains(article, `class="material-name"`) {
		t.Fatalf("filament chip missing:\n%s", article)
	}
	if !strings.Contains(article, `data-tooltip="Bambu PLA Basic — Crimson"`) || !strings.Contains(article, ">Crimson<") {
		t.Fatalf("filament chip = %s, want Crimson from JobFilaments", article)
	}
}

func assertClassText(t *testing.T, html, class, want string) {
	t.Helper()
	got, ok := classText(html, class)
	if !ok || strings.TrimSpace(got) != want {
		t.Fatalf(".%s = %q, want %q\n%s", class, got, want, html)
	}
}

func assertOverlayOnThumbnail(t *testing.T, article string) {
	t.Helper()
	img := strings.Index(article, "job-thumbnail")
	overlay := strings.Index(article, `class="error-overlay"`)
	if img < 0 || overlay < img {
		t.Fatalf(".error-overlay is not on the thumbnail:\n%s", article)
	}
	if strings.Contains(article[img:overlay], "</div>") {
		t.Fatalf(".error-overlay is outside the thumbnail box:\n%s", article)
	}
}

func assertOverlayTitleEqualsText(t *testing.T, article string) {
	t.Helper()
	text, ok := classText(article, "error-overlay")
	if !ok {
		t.Fatalf(".error-overlay missing:\n%s", article)
	}
	needle := `class="error-overlay"`
	i := strings.Index(article, needle)
	openStart := strings.LastIndex(article[:i], "<")
	relEnd := strings.Index(article[i:], ">")
	if openStart < 0 || relEnd < 0 {
		t.Fatalf(".error-overlay tag is not closed:\n%s", article)
	}
	tag := article[openStart : i+relEnd]
	title := `title="` + text + `"`
	if !strings.Contains(tag, title) {
		t.Fatalf(".error-overlay title = %s, want %s", tag, title)
	}
}

func assertErrorOverlayStyle(t *testing.T, pageHTML string) {
	t.Helper()
	const marker = ".error-overlay {"
	i := strings.Index(pageHTML, marker)
	if i < 0 {
		t.Fatalf(".error-overlay rule missing:\n%s", pageHTML)
	}
	end := strings.Index(pageHTML[i:], "}")
	if end < 0 {
		t.Fatalf(".error-overlay rule is not closed:\n%s", pageHTML)
	}
	rule := pageHTML[i : i+end+1]
	for _, want := range []string{
		"position: absolute",
		"bottom: 0",
		"left: 0",
		"right: 0",
		"-webkit-line-clamp: 2",
		"-webkit-box-orient: vertical",
		"overflow: hidden",
		"rgba(220,38,38,0.92)",
		"color: #fff",
	} {
		if !strings.Contains(rule, want) {
			t.Fatalf(".error-overlay rule = %s, want %s", rule, want)
		}
	}
	if strings.Contains(rule, "top:") || strings.Contains(rule, "nowrap") {
		t.Fatalf(".error-overlay rule = %s, want a bottom two-line clamp", rule)
	}
}

func assertNoProgress(t *testing.T, article string) {
	t.Helper()
	if strings.Contains(article, `class="progress"`) || strings.Contains(article, `class="time-left"`) {
		t.Fatalf("progress rendered without a percent:\n%s", article)
	}
}

func assertNoTelemetryBanner(t *testing.T, pageHTML string) {
	t.Helper()
	if strings.Contains(pageHTML, `class="error"`) {
		t.Fatalf("telemetry miss rendered a banner:\n%s", pageHTML)
	}
}

func assertCachedTelemetry(t *testing.T, api *viewClient) {
	t.Helper()
	if api.telemetryREST != 0 {
		t.Fatalf("GetPrintJobTelemetry REST calls = %d, want 0", api.telemetryREST)
	}
	calls := api.callList()
	cached := false
	for _, call := range calls {
		if call == "get-print-job-telemetry" {
			t.Fatalf("calls = %v, want no GetPrintJobTelemetry REST call", calls)
		}
		if call == "get-telemetry" {
			cached = true
		}
	}
	if !cached {
		t.Fatalf("calls = %v, want the cached get-telemetry read", calls)
	}
}

func printerArticleClass(article string) bool {
	return strings.Contains(article, `class="printer"`) || strings.Contains(article, `class="printer `)
}

func assertStatusBlock(t *testing.T, pageHTML, id, status, color string) string {
	t.Helper()
	article := articleByID(t, pageHTML, "printer-"+id)
	wantClass := `class="printer status-` + status + `"`
	wantData := `data-status="` + status + `"`
	if !strings.Contains(article, wantClass) || !strings.Contains(article, wantData) {
		t.Fatalf("#printer-%s = %s, want %s and %s", id, article, wantClass, wantData)
	}
	assertStatusBackground(t, pageHTML, "status-"+status, color)
	return article
}

func assertStatusBackground(t *testing.T, pageHTML, className, color string) {
	t.Helper()
	i := strings.Index(pageHTML, className)
	if i < 0 {
		t.Fatalf("%s missing:\n%s", className, pageHTML)
	}
	styleStart := strings.LastIndex(pageHTML[:i], "<style>")
	styleEnd := strings.Index(pageHTML[i:], "</style>")
	if styleStart < 0 || styleEnd < 0 {
		t.Fatalf("%s is outside a stylesheet:\n%s", className, pageHTML)
	}
	block := pageHTML[styleStart : i+styleEnd]
	if !strings.Contains(block, color) || strings.Contains(block, "nav a.active") {
		t.Fatalf("%s stylesheet = %s, want background %s", className, block, color)
	}
}

func assertJobThumbnail(t *testing.T, article, buildURI, partURI string) {
	t.Helper()
	if !strings.Contains(article, `<img class="job-thumbnail" src="`+buildURI+`"`) {
		t.Fatalf("thumbnail src = %s, want %s", article, buildURI)
	}
	if partURI != "" && strings.Contains(article, partURI) {
		t.Fatalf("thumbnail used thumbnailUri while buildThumbnailUri is set:\n%s", article)
	}
}

func assertReadyToggle(t *testing.T, article, id string, checked bool) {
	t.Helper()
	tag := readyInput(t, article, id)
	if !strings.Contains(tag, `type="checkbox"`) || strings.Contains(tag, "disabled") {
		t.Fatalf("#ready-%s = %s, want an enabled checkbox", id, tag)
	}
	if strings.Contains(tag, "checked") != checked {
		t.Fatalf("#ready-%s checked = %v, want %v: %s", id, strings.Contains(tag, "checked"), checked, tag)
	}
}

func readyInput(t *testing.T, article, id string) string {
	t.Helper()
	marker := `id="ready-` + id + `"`
	i := strings.Index(article, marker)
	if i < 0 {
		t.Fatalf("#ready-%s missing:\n%s", id, article)
	}
	start := strings.LastIndex(article[:i], "<input")
	if start < 0 {
		t.Fatalf("#ready-%s is not an input:\n%s", id, article)
	}
	end := strings.Index(article[start:], ">")
	if end < 0 {
		t.Fatalf("#ready-%s tag is not closed:\n%s", id, article)
	}
	return article[start : start+end+1]
}

func assertNoJobPreview(t *testing.T, article string) {
	t.Helper()
	if strings.Contains(article, "job-thumbnail") || strings.Contains(article, "<img") || strings.Contains(article, `class="material-list"`) {
		t.Fatalf("block showed a thumbnail or filament list:\n%s", article)
	}
}

func assertNoGroupMatching(t *testing.T, api *viewClient) {
	t.Helper()
	for _, call := range api.callList() {
		if call == "group-matching" || call == "troubleshoot" {
			t.Fatalf("calls = %v, want no group matching", api.callList())
		}
	}
}

func TestPrintersPageLowPriorityQueue(t *testing.T) {
	const thumb = "https://cdn.example/hexagon.png"
	api := newAssignedClient(readyPrinter("p-low", "Alpha", true))
	gold := "#CEA629FF"
	api.variants = append(api.variants, printago.MaterialVariant{
		ID: "var-gold", MaterialID: "mat-pla", Name: "Classic Gold Sparkle", Color: &gold,
	})
	api.partAssignments = append(api.partAssignments, printago.PartMaterialAssignment{
		ID: "a-gold", PartID: "part-next", MaterialID: "mat-pla", VariantID: "var-gold", Index: 1,
	})
	job := previewJob("job-low", thumb, 1000)
	job.Priority = smartqueue.LowPriority
	job.Extensions = &printago.PrintJobExtensions{ThreeMF: &printago.PrintJob3MF{PlateID: 4}}
	job.PartBuild = &printago.PartBuild{PartCopy: &printago.PartCopy{Metadata: &printago.PartMetadata{
		Plates: []printago.PartPlate{{ID: 4, FilamentIDs: []string{"1"}}},
	}}}
	api.jobs = []printago.PrintJob{job}
	api.groupResult = printago.GroupMatchingResult{Groups: []printago.MatchGroup{
		matchedGroup("job-low", "p-low"),
	}}

	off := renderPrinters(t, newDisabledPlanServer(t, api))
	article := articleByID(t, off, "printer-p-low")
	assertNoJobPreview(t, article)
	assertPrinterBadge(t, off, "p-low", "Alpha", "Unmatched", "unmatched")

	api.settings.ProcessLowPriorityJobs = true
	on := renderPrinters(t, newDisabledPlanServer(t, api))
	shown := articleByID(t, on, "printer-p-low")
	assertJobThumbnail(t, shown, thumb, "")
	assertPrinterBadge(t, on, "p-low", "Alpha", "Ready", "ready")
	if !strings.Contains(shown, "Crimson") || strings.Contains(shown, "Classic Gold Sparkle") {
		t.Fatalf("plate filaments = %s, want Crimson only", shown)
	}
}

func newDisabledPlanServer(t *testing.T, api *viewClient) *Server {
	t.Helper()
	return newPrintersPlanServer(t, api, &smartqueue.Plan{Enabled: false})
}

func previewJob(id, buildURI string, order int) printago.PrintJob {
	job := pendingPreviewJob(id, buildURI, "")
	job.QueueOrder = order
	return job
}

func matchedGroup(id string, printerIDs ...string) printago.MatchGroup {
	printers := make([]printago.MatchPrinterVerdict, len(printerIDs))
	for i, printerID := range printerIDs {
		printers[i] = printago.MatchPrinterVerdict{PrinterID: printerID, Matched: true}
	}
	return printago.MatchGroup{
		MemberPrintJobIDs:        []string{id},
		RepresentativePrintJobID: id,
		Printers:                 printers,
	}
}

func tagsMatchGroup(id string, printerIDs ...string) printago.GroupMatchingResult {
	printers := make([]printago.MatchPrinterVerdict, len(printerIDs))
	for i, printerID := range printerIDs {
		printers[i] = printago.MatchPrinterVerdict{PrinterID: printerID, FirstFailedCheck: "tags-match"}
	}
	return printago.GroupMatchingResult{Groups: []printago.MatchGroup{{
		MemberPrintJobIDs:        []string{id},
		RepresentativePrintJobID: id,
		Printers:                 printers,
	}}}
}

func tagTrouble(printerID string, comparisons ...printago.TroubleshootComparison) printago.MatchingTroubleshootResult {
	return tagTroubleBoth(comparisons[0], printerID)
}

func tagTroubleBoth(comparison printago.TroubleshootComparison, printerIDs ...string) printago.MatchingTroubleshootResult {
	printers := make([]printago.TroubleshootPrinter, len(printerIDs))
	for i, printerID := range printerIDs {
		printers[i] = printago.TroubleshootPrinter{
			PrinterID: printerID,
			Checks: []printago.TroubleshootCheck{{
				Code:        "tags-match",
				Passed:      false,
				Comparisons: []printago.TroubleshootComparison{comparison},
			}},
		}
	}
	return printago.MatchingTroubleshootResult{Printers: printers}
}

func assertGroupCalls(t *testing.T, api *viewClient, want ...[]string) {
	t.Helper()
	got := api.groupIDCalls()
	if len(got) != len(want) {
		t.Fatalf("group matching calls = %v, want %v", got, want)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Fatalf("group matching call %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func assertTroubleshootCalls(t *testing.T, api *viewClient, want ...string) {
	t.Helper()
	got := api.troubleshootIDCalls()
	if !slices.Equal(got, want) {
		t.Fatalf("troubleshoot calls = %v, want %v", got, want)
	}
}

func classText(html, class string) (string, bool) {
	needle := `class="` + class + `"`
	i := strings.Index(html, needle)
	if i < 0 {
		return "", false
	}
	openEnd := strings.Index(html[i:], ">")
	if openEnd < 0 {
		return "", false
	}
	contentStart := i + openEnd + 1
	openStart := strings.LastIndex(html[:i], "<")
	if openStart < 0 {
		return "", false
	}
	tag := html[openStart+1:]
	if sp := strings.IndexAny(tag, " \t\n>"); sp >= 0 {
		tag = tag[:sp]
	}
	closeAt := strings.Index(html[contentStart:], "</"+tag+">")
	if closeAt < 0 {
		return "", false
	}
	return html[contentStart : contentStart+closeAt], true
}

// countedStore loads every collection the stale line counts, including one
// successful active-job refresh, on a clock the test moves.
type countedStore struct {
	store *printago.Store
	now   time.Time
}

func newCountedStore(t *testing.T, api *viewClient) *countedStore {
	t.Helper()
	cs := &countedStore{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	cs.store = printago.NewStore(api)
	cs.store.SetNow(func() time.Time { return cs.now })
	cs.refreshCounted(t)
	cs.store.RefreshActivePrintJobs(context.Background())
	if got := cs.store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty after the first active success", got)
	}
	if cs.store.RESTAt("active_print_jobs").IsZero() {
		t.Fatal("active clock unset after the first success")
	}
	return cs
}

func (cs *countedStore) refreshCounted(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	cs.store.RefreshPrinters(ctx)
	cs.store.RefreshPrinterSlots(ctx)
	cs.store.RefreshMaterials(ctx)
	cs.store.RefreshMaterialVariants(ctx)
	cs.store.RefreshPrintJobs(ctx)
	cs.store.RefreshPartAssignments(ctx)
}

// staleFromActiveClock leaves the active-job clock one nanosecond past one
// minute and refreshes every other counted clock inside its interval.
func (cs *countedStore) staleFromActiveClock(t *testing.T) {
	t.Helper()
	activeAt := cs.store.RESTAt("active_print_jobs")
	cs.now = activeAt.Add(time.Minute)
	cs.refreshCounted(t)
	cs.now = activeAt.Add(time.Minute + time.Nanosecond)
	if got := cs.store.DataStatusText(); got != "Data is stale" {
		t.Fatalf("DataStatusText = %q, want Data is stale from the active clock", got)
	}
	cs.assertOthersFresh(t)
	if age := cs.now.Sub(cs.store.RESTAt("active_print_jobs")); age <= time.Minute {
		t.Fatalf("active clock age = %s, want older than one minute", age)
	}
}

func (cs *countedStore) assertCountedFresh(t *testing.T) {
	t.Helper()
	cs.assertOthersFresh(t)
	if age := cs.now.Sub(cs.store.RESTAt("active_print_jobs")); age > time.Minute {
		t.Fatalf("active clock age = %s, want within one minute", age)
	}
}

func (cs *countedStore) assertOthersFresh(t *testing.T) {
	t.Helper()
	short := []string{"printers", "printer_slots", "part_material_assignments", "print_jobs"}
	for _, name := range short {
		at := cs.store.RESTAt(name)
		if at.IsZero() || cs.now.Sub(at) > time.Minute {
			t.Fatalf("%s clock %s is not fresh at %s", name, at, cs.now)
		}
	}
	for _, name := range []string{"materials", "material_variants"} {
		at := cs.store.RESTAt(name)
		if at.IsZero() || cs.now.Sub(at) > 5*time.Minute {
			t.Fatalf("%s clock %s is not fresh at %s", name, at, cs.now)
		}
	}
	if at := cs.store.PartBuildAt(); at.IsZero() || cs.now.Sub(at) > time.Minute {
		t.Fatalf("part build clock %s is not fresh at %s", at, cs.now)
	}
}
