package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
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
	if !strings.Contains(article, `class="printer"`) || !strings.Contains(article, `class="printer-name"`) {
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
