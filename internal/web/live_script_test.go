package web

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dop251/goja"

	"github.com/bandesz/printago-buddy/internal/printago"
)

const liveQueueHTML = `<form id="half-life" action="/half-life" method="POST"><input id="half-life-input" name="halfLife" value="2h"><button type="submit">Save</button></form>` +
	`<span id="live-status">Connecting…</span>` +
	`<span id="data-status"></span>` +
	`<div id="queue-live"><table><tbody>` +
	`<tr id="job-aaa"><td>old</td></tr>` +
	`<tr class="section-divider"><td>Low priority</td></tr>` +
	`<tr id="job-bbb"><td>low</td></tr>` +
	`</tbody></table></div>`

const liveQueryErrorHTML = `<form id="half-life" action="/half-life" method="POST"><input id="half-life-input" name="halfLife" value="2h"></form>` +
	`<span id="live-status">Connecting…</span>` +
	`<div id="queue-live"><div class="error">disk full</div><table><tbody>` +
	`<tr id="job-aaa"><td>old</td></tr>` +
	`</tbody></table></div>`

const liveQueueBodyHTML = `<body data-live-page="queue" data-live-root="queue-live">` + liveQueueHTML + `</body>`

const livePrintersHTML = `<body data-live-page="printers" data-live-root="printers-live">` +
	`<span id="live-status">Connecting…</span>` +
	`<span id="data-status"></span>` +
	`<div id="printers-live"><div id="printers">` +
	`<article id="printer-aaa" data-status="unmatched"><div class="printer-name">Alpha</div>` +
	`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="aaa"><input type="hidden" name="ready" value="on">` +
	`<button type="submit" id="ready-aaa" class="ready-off"></button></form></article>` +
	`<article id="printer-bbb" data-status="running"><div class="printer-name">Beta</div>` +
	`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="bbb"><input type="hidden" name="ready" value="on">` +
	`<button type="submit" id="ready-bbb" class="ready-off" disabled></button></form></article>` +
	`</div></div></body>`

const livePrintersPanelHTML = `<body data-live-page="printers" data-live-root="printers-live">` +
	`<span id="live-status">Connecting…</span>` +
	`<span id="data-status"></span>` +
	`<div id="printers-live"><div id="printers">` +
	`<article class="printer" id="printer-aaa" data-status="unmatched">` +
	`<div class="printer-name">Alpha</div>` +
	`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="aaa"><input type="hidden" name="ready" value="on">` +
	`<input id="ready-aaa" type="checkbox"></form>` +
	`<template id="panel-aaa"><div id="printer-panel-title">Alpha</div><span class="status-badge">Unmatched</span></template>` +
	`</article>` +
	`</div></div>` +
	`<div id="printer-panel" hidden>` +
	`<div id="printer-panel-backdrop"></div>` +
	`<div role="dialog">` +
	`<div id="printer-panel-heading"><button type="button" id="printer-panel-close">Close</button></div>` +
	`<div id="printer-panel-error"></div>` +
	`<div id="printer-panel-body"></div>` +
	`</div></div></body>`

const livePrinterCommandForms = `<form method="POST" action="/printers/command"><input type="hidden" name="id" value="aaa"><input type="hidden" name="command" value="pause"><button type="submit" id="pause-print">Pause</button></form>` +
	`<form method="POST" action="/printers/command"><input type="hidden" name="id" value="aaa"><input type="hidden" name="command" value="resume"><button type="submit" id="resume-print">Resume</button></form>` +
	`<form method="POST" action="/printers/command" onsubmit="return confirm('Stop the printer?')"><input type="hidden" name="id" value="aaa"><input type="hidden" name="command" value="stop"><button type="submit" id="stop-print">Stop</button></form>` +
	`<form method="POST" action="/printers/light"><input type="hidden" name="id" value="aaa"><input type="hidden" name="light" value="chamber"><input type="hidden" name="state" value="on"><label>Chamber<input id="light-chamber" type="checkbox"></label></form>`

const livePrinterCommandPanelHTML = `<body data-live-page="printers" data-live-root="printers-live">` +
	`<span id="live-status">Connecting…</span>` +
	`<span id="data-status"></span>` +
	`<div id="printers-live"><div id="printers">` +
	`<article class="printer" id="printer-aaa" data-status="unmatched">` +
	`<div class="printer-name">Alpha</div>` +
	`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="aaa"><input type="hidden" name="ready" value="on">` +
	`<input id="ready-aaa" type="checkbox"></form>` +
	`<template id="panel-aaa"><div id="printer-panel-title">Alpha</div><span class="status-badge">Unmatched</span>` +
	livePrinterCommandForms +
	`</template>` +
	`</article>` +
	`</div></div>` +
	`<div id="printer-panel" hidden>` +
	`<div id="printer-panel-backdrop"></div>` +
	`<div role="dialog">` +
	`<div id="printer-panel-heading"><button type="button" id="printer-panel-close">Close</button></div>` +
	`<div id="printer-panel-error"></div>` +
	`<div id="printer-panel-body"></div>` +
	`</div></div></body>`

const liveJobControlForms = `<form method="POST" action="/printers/jobs/pause"><input type="hidden" name="id" value="job-run"><button type="submit" id="pause-print">Pause</button></form>` +
	`<form method="POST" action="/printers/jobs/resume"><input type="hidden" name="id" value="job-run"><button type="submit" id="resume-print" disabled>Resume</button></form>` +
	`<form method="POST" action="/printers/jobs/cancel" onsubmit="return confirm('Cancel this job?')"><input type="hidden" name="id" value="job-run"><button type="submit" id="stop-print">Stop</button></form>`

const livePrintersJobPanelHTML = `<body data-live-page="printers" data-live-root="printers-live">` +
	`<span id="live-status">Connecting…</span>` +
	`<span id="data-status"></span>` +
	`<div id="printers-live"><div id="printers">` +
	`<article class="printer" id="printer-aaa" data-status="running">` +
	`<div class="printer-name">Alpha</div>` +
	`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="aaa"><input type="hidden" name="ready" value="on">` +
	`<input id="ready-aaa" type="checkbox"></form>` +
	`<template id="panel-aaa"><div id="printer-panel-title">Alpha</div><span class="status-badge">Printing</span>` +
	liveJobControlForms +
	`</template>` +
	`</article>` +
	`</div></div>` +
	`<div id="printer-panel" hidden>` +
	`<div id="printer-panel-backdrop"></div>` +
	`<div role="dialog">` +
	`<div id="printer-panel-heading"><button type="button" id="printer-panel-close">Close</button></div>` +
	`<div id="printer-panel-error"></div>` +
	`<div id="printer-panel-body"></div>` +
	`</div></div></body>`

func TestLiveScript(t *testing.T) {
	t.Run("socket url", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local:8889", liveQueueHTML)
		jsEqual(t, vm, "socketCount()", "1")
		jsEqual(t, vm, "socketURL(0)", "ws://buddy.local:8889/live?page=queue")

		secure := newLiveVM(t, "https:", "buddy.example", liveQueueHTML)
		jsEqual(t, secure, "socketURL(0)", "wss://buddy.example/live?page=queue")
	})

	t.Run("queue body attributes", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local:8889", liveQueueBodyHTML)
		jsEqual(t, vm, "socketURL(0)", "ws://buddy.local:8889/live?page=queue")
		jsRun(t, vm, `document.getElementById('half-life-input').value = 'draft'`)
		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: 'normal', before: 'aaa', html: '<tr id="job-ccc"><td>c</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,divider,job-bbb")
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><p class="empty">No pending print jobs.</p></div>')`)
		jsEqual(t, vm, "halfLifeValue()", "draft")
		jsEqual(t, vm, "queueText()", "No pending print jobs.")
		jsEqual(t, vm, "hasJob('aaa')", "no")
		jsEqual(t, vm, "hasJob('ccc')", "no")
	})

	t.Run("page includes script", func(t *testing.T) {
		src := liveScriptSource(t)
		if strings.Contains(src, "location.reload") {
			t.Fatal("live.js contains location.reload")
		}
		api := &recordingClient{jobs: []printago.PrintJob{sharedCopy("copy-old", time.Hour)}}
		srv, _ := newQueuePage(t, api)
		html := renderQueue(t, srv)
		if !strings.Contains(html, "function liveApplySnapshot") || !strings.Contains(html, "/live?page=queue") {
			t.Fatal("GET /queue does not include the live script")
		}
		script := html[strings.LastIndex(html, "<script>"):]
		if strings.Contains(script, "location.reload") {
			t.Fatal("inlined script contains location.reload")
		}
		if !strings.Contains(script, "replace(/</g") {
			t.Fatal("inlined script was escaped")
		}
		assertConnecting(t, html)
	})

	t.Run("submit", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsRun(t, vm, `var sentForm = {action: '/prioritize-job', elements: [{name: 'id', value: 'aaa', type: 'hidden'}]};`)
		jsEqual(t, vm, "submitForm(sentForm)", "prevented")
		jsEqual(t, vm, "submitForm(sentForm)", "prevented")
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchMethod()", "POST")
		jsEqual(t, vm, "fetchType()", "application/x-www-form-urlencoded")
		jsEqual(t, vm, "fetchBody()", "id=aaa")
		jsEqual(t, vm, "fetchURL()", "/prioritize-job")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")

		jsRun(t, vm, `document.onsubmit({target: sentForm, defaultPrevented: true, preventDefault: function() { this.defaultPrevented = false; }})`)
		jsEqual(t, vm, "fetchCount()", "1")

		jsRun(t, vm, `resolveFetch(422, 'invalid job id')`)
		jsEqual(t, vm, "errorText()", "invalid job id")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsEqual(t, vm, "halfLifeValue()", "2h")

		jsEqual(t, vm, "submitForm(sentForm)", "prevented")
		jsEqual(t, vm, "fetchCount()", "2")
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsEqual(t, vm, "halfLifeValue()", "2h")

		jsRun(t, vm, `liveSetActionError('invalid job id')`)
		jsEqual(t, vm, "submitForm(sentForm)", "prevented")
		jsRun(t, vm, `resolveFetch(400, 'bad request')`)
		jsEqual(t, vm, "errorText()", "invalid job id")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
	})

	t.Run("snapshot keeps half-life", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `document.getElementById('half-life-input').value = 'draft'`)
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><p class="empty">No pending print jobs.</p></div>')`)
		jsEqual(t, vm, "halfLifeValue()", "draft")
		jsEqual(t, vm, "hasJob('aaa')", "no")
		jsEqual(t, vm, "queueText()", "No pending print jobs.")
		jsEqual(t, vm, "document.getElementById('half-life-input') !== null ? 'yes' : 'no'", "yes")
	})

	t.Run("half-life save", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `document.getElementById('half-life-input').value = ' 1h '`)
		jsEqual(t, vm, "submitForm(document.getElementById('half-life'))", "prevented")
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchBody()", "halfLife=%201h%20")
		jsEqual(t, vm, "fetchURL()", "/half-life")
		jsEqual(t, vm, "submitForm(document.getElementById('half-life'))", "prevented")
		jsEqual(t, vm, "fetchCount()", "1")
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "halfLifeValue()", "1h")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsEqual(t, vm, "errorText()", "")

		jsRun(t, vm, `document.getElementById('half-life-input').value = 'abc'`)
		jsEqual(t, vm, "submitForm(document.getElementById('half-life'))", "prevented")
		jsRun(t, vm, `resolveFetch(422, 'Invalid half-life: abc')`)
		jsEqual(t, vm, "errorText()", "Invalid half-life: abc")
		jsEqual(t, vm, "halfLifeValue()", "abc")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
	})

	t.Run("upsert", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `document.getElementById('half-life-input').value = ' 9h '`)
		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: 'normal', before: 'aaa', html: '<tr id="job-ccc"><td>c</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,divider,job-bbb")
		jsRun(t, vm, `liveApplyUpsert({id: 'ddd', section: 'normal', before: '', html: '<tr id="job-ddd"><td>d</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,job-ddd,divider,job-bbb")
		jsRun(t, vm, `liveApplyUpsert({id: 'eee', section: 'low', before: 'bbb', html: '<tr id="job-eee"><td>e</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,job-ddd,divider,job-eee,job-bbb")
		jsRun(t, vm, `liveApplyUpsert({id: 'fff', section: 'low', before: '', html: '<tr id="job-fff"><td>f</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,job-ddd,divider,job-eee,job-bbb,job-fff")
		jsEqual(t, vm, "halfLifeValue()", " 9h ")

		jsRun(t, vm, `liveApplyUpsert({id: 'aaa', section: 'low', before: '', html: '<tr id="job-aaa"><td>moved</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-ddd,divider,job-eee,job-bbb,job-fff,job-aaa")
		jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "moved")
	})

	t.Run("missing before", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `liveApplyUpsert({id: 'aaa', section: 'normal', before: 'missing', html: '<tr id="job-aaa"><td>kept</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "kept")

		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: 'low', before: 'missing', html: '<tr id="job-ccc"><td>c</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb,job-ccc")

		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><table><tbody><tr id="job-aaa"><td>old</td></tr></tbody></table></div>')`)
		jsRun(t, vm, `liveApplyUpsert({id: 'ddd', section: 'normal', before: 'missing', html: '<tr id="job-ddd"><td>d</td></tr>'})`)
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,job-ddd")
		jsEqual(t, vm, "document.getElementById('job-ddd').textContent", "d")
	})

	t.Run("remove", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `liveApplyRemove('aaa')`)
		jsEqual(t, vm, "hasJob('aaa')", "no")
		jsEqual(t, vm, "tbodyMarks()", "divider,job-bbb")
		jsEqual(t, vm, "halfLifeValue()", "2h")
	})

	t.Run("action error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `liveSetActionError('invalid job id')`)
		jsEqual(t, vm, "errorText()", "invalid job id")
		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: 'normal', before: 'aaa', html: '<tr id="job-ccc"><td>c</td></tr>'})`)
		jsEqual(t, vm, "errorText()", "invalid job id")
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,divider,job-bbb")
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><table><tbody><tr id="job-aaa"><td>old</td></tr></tbody></table></div>')`)
		jsEqual(t, vm, "errorText()", "invalid job id")
		jsEqual(t, vm, "halfLifeValue()", "2h")
		jsRun(t, vm, `liveSetActionError('')`)
		jsEqual(t, vm, "errorText()", "")

		jsRun(t, vm, `liveSetActionError('invalid job id')`)
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><div class="error">poll failed</div><table><tbody><tr id="job-aaa"><td>old</td></tr></tbody></table></div>')`)
		jsEqual(t, vm, "errorText()", "poll failed")
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><table><tbody><tr id="job-aaa"><td>old</td></tr></tbody></table></div>')`)
		jsEqual(t, vm, "errorText()", "")

		jsRun(t, vm, `liveSetActionError('a<b')`)
		jsEqual(t, vm, "errorText()", "a<b")
	})

	t.Run("query error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueryErrorHTML)
		jsEqual(t, vm, "errorText()", "disk full")
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><p class="empty">No pending print jobs.</p></div>')`)
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "queueText().indexOf('disk full') < 0 ? 'gone' : queueText()", "gone")

		again := newLiveVM(t, "http:", "buddy.local", liveQueryErrorHTML)
		jsRun(t, again, `liveApplySnapshot('<div id="queue-live"><div class="error">poll failed</div><p class="empty">No pending print jobs.</p></div>')`)
		jsEqual(t, again, "errorText()", "poll failed")
		jsEqual(t, again, "queueText().indexOf('disk full') < 0 ? 'gone' : queueText()", "gone")
	})

	t.Run("status", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsEqual(t, vm, "liveStatus()", "Connecting…")
		jsEqual(t, vm, "statusText()", "Connecting…")
		jsRun(t, vm, "sockets[0].onopen()")
		jsEqual(t, vm, "liveStatus()", "Connecting…")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="queue-live"><p class="empty">No pending print jobs.</p></div>'})})`)
		jsEqual(t, vm, "liveStatus()", "Live")
		jsEqual(t, vm, "statusText()", "Live")
		jsEqual(t, vm, "queueText()", "No pending print jobs.")
	})

	t.Run("bad frame", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: '{'})`)
		jsEqual(t, vm, "socketCount()", "1")
		jsEqual(t, vm, "String(sockets[0].readyState)", "1")
		jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'remove', id: 'aaa'})})`)
		jsEqual(t, vm, "hasJob('aaa')", "no")
		jsEqual(t, vm, "socketCount()", "1")
	})

	t.Run("upsert frame", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'upsert', id: 'ccc', section: 'normal', before: 'aaa', html: '<tr id="job-ccc"><td>c</td></tr>'})})`)
		jsEqual(t, vm, "tbodyMarks()", "job-ccc,job-aaa,divider,job-bbb")
		jsEqual(t, vm, "socketCount()", "1")
		jsEqual(t, vm, "String(sockets[0].readyState)", "1")
	})

	t.Run("schedule delay", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsEqual(t, vm, "[liveScheduleDelay(1), liveScheduleDelay(2), liveScheduleDelay(3), liveScheduleDelay(4), liveScheduleDelay(5)].join(',')", "1000,2000,4000,15000,15000")
	})
}

func TestLiveScriptNextPrinter(t *testing.T) {
	vm := newLiveVM(t, "http:", "buddy.local", "<div id=\"next-printer\">next printer available in\n4 minutes</div>"+liveQueueHTML)
	jsEqual(t, vm, "nextPrinterText()", "next printer available in\n4 minutes")

	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'next-printer', text: 'next printer available in\n2 minutes'})})`)
	jsEqual(t, vm, "nextPrinterText()", "next printer available in\n2 minutes")
	jsEqual(t, vm, "dataStatusText()", "")

	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'next-printer', text: ''})})`)
	jsEqual(t, vm, "nextPrinterText()", "")
}

func TestLiveScriptDataStatus(t *testing.T) {
	vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
	jsEqual(t, vm, "dataStatusText()", "")
	jsEqual(t, vm, "statusText()", "Connecting…")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")

	jsRun(t, vm, "sockets[0].onopen()")
	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="queue-live"><p class="empty">No pending print jobs.</p></div>'})})`)
	jsEqual(t, vm, "liveStatus()", "Live")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "dataStatusText()", "")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "queueText()", "No pending print jobs.")

	jsRun(t, vm, `liveApplyDataStatus("Data is stale")`)
	jsEqual(t, vm, "dataStatusText()", "Data is stale")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "queueText()", "No pending print jobs.")

	jsRun(t, vm, `liveApplyDataStatus("")`)
	jsEqual(t, vm, "dataStatusText()", "")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "queueText()", "No pending print jobs.")

	jsRun(t, vm, `liveApplyDataStatus()`)
	jsEqual(t, vm, "dataStatusText()", "")

	jsRun(t, vm, `liveApplyDataStatus("Data is stale")`)
	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="queue-live"><table><tbody><tr id="job-aaa"><td>kept</td></tr></tbody></table></div>'})})`)
	jsEqual(t, vm, "dataStatusText()", "Data is stale")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "kept")

	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'data-status', text: ''})})`)
	jsEqual(t, vm, "dataStatusText()", "")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "kept")

	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'data-status', text: 'Data is stale'})})`)
	jsEqual(t, vm, "dataStatusText()", "Data is stale")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "halfLifeValue()", "2h")
	jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "kept")

	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'data-status'})})`)
	jsEqual(t, vm, "dataStatusText()", "")
	jsEqual(t, vm, "statusText()", "Live")
	jsEqual(t, vm, "document.getElementById('job-aaa').textContent", "kept")
}

func TestLiveScriptStaysConnecting(t *testing.T) {
	vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
	jsEqual(t, vm, "liveStatus()", "Connecting…")
	jsEqual(t, vm, "statusText()", "Connecting…")
	jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
	jsRun(t, vm, "sockets[0].onclose()")
	jsEqual(t, vm, "liveStatus()", "Connecting…")
	jsEqual(t, vm, "statusText()", "Connecting…")
	jsEqual(t, vm, "tbodyMarks()", "job-aaa,divider,job-bbb")
	jsEqual(t, vm, "pendingDelay()", "1000")
}

func TestLiveScriptReconnect(t *testing.T) {
	vm := newLiveVM(t, "http:", "buddy.local:8889", liveQueueHTML)
	jsRun(t, vm, `document.getElementById('half-life-input').value = 'unsaved'`)
	jsRun(t, vm, "sockets[0].onopen()")
	jsEqual(t, vm, "liveStatus()", "Connecting…")
	jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="queue-live"><table><tbody><tr id="job-aaa"><td>old</td></tr></tbody></table></div>'})})`)
	jsEqual(t, vm, "liveStatus()", "Live")
	jsEqual(t, vm, "document.getElementById('live-status').className", "is-live")
	jsRun(t, vm, "sockets[0].onclose()")
	jsEqual(t, vm, "liveStatus()", "Reconnecting…")
	jsEqual(t, vm, "document.getElementById('live-status').className", "is-reconnecting")
	jsEqual(t, vm, "statusText()", "Reconnecting…")
	jsEqual(t, vm, "halfLifeValue()", "unsaved")
	jsEqual(t, vm, "hasJob('aaa')", "yes")
	jsEqual(t, vm, "pendingDelay()", "1000")

	jsEqual(t, vm, "fireNextTimer()", "1000")
	jsEqual(t, vm, "socketCount()", "2")
	jsRun(t, vm, "sockets[1].onclose()")
	jsEqual(t, vm, "pendingDelay()", "2000")
	jsEqual(t, vm, "fireNextTimer()", "2000")
	jsRun(t, vm, "sockets[2].onclose()")
	jsEqual(t, vm, "pendingDelay()", "4000")
	jsEqual(t, vm, "fireNextTimer()", "4000")
	jsRun(t, vm, "sockets[3].onclose()")
	jsEqual(t, vm, "pendingDelay()", "15000")
	jsEqual(t, vm, "fireNextTimer()", "15000")
	jsRun(t, vm, "sockets[4].onclose()")
	jsEqual(t, vm, "pendingDelay()", "15000")

	jsEqual(t, vm, "fireNextTimer()", "15000")
	jsRun(t, vm, "sockets[5].onopen()")
	jsRun(t, vm, "sockets[5].onclose()")
	jsEqual(t, vm, "pendingDelay()", "1000")

	fresh := newLiveVM(t, "http:", "buddy.local:8889", liveQueueHTML)
	jsRun(t, fresh, "sockets[0].onopen()")
	jsRun(t, fresh, "sockets[0].onclose()")
	jsEqual(t, fresh, "pendingDelay()", "1000")
	jsRun(t, fresh, "liveOnVisible()")
	jsEqual(t, fresh, "socketCount()", "2")
	jsEqual(t, fresh, "socketURL(1)", "ws://buddy.local:8889/live?page=queue")
	jsEqual(t, fresh, "pendingDelay()", "")
	jsEqual(t, fresh, "fireNextTimer()", "")
	jsEqual(t, fresh, "socketCount()", "2")
	jsEqual(t, fresh, "liveStatus()", "Reconnecting…")

	jsRun(t, fresh, "sockets[1].onopen()")
	jsRun(t, fresh, "liveOnVisible()")
	jsEqual(t, fresh, "socketCount()", "2")

	shown := newLiveVM(t, "http:", "buddy.local:8889", liveQueueHTML)
	jsRun(t, shown, "sockets[0].onopen()")
	jsRun(t, shown, "sockets[0].onclose()")
	jsRun(t, shown, "window.onpageshow()")
	jsEqual(t, shown, "socketCount()", "2")
	jsEqual(t, shown, "pendingDelay()", "")

	hidden := newLiveVM(t, "http:", "buddy.local:8889", liveQueueHTML)
	jsRun(t, hidden, "sockets[0].onopen()")
	jsRun(t, hidden, "sockets[0].onclose()")
	jsRun(t, hidden, `document.visibilityState = 'hidden'; document.onvisibilitychange()`)
	jsEqual(t, hidden, "socketCount()", "1")
	jsRun(t, hidden, `document.visibilityState = 'visible'; document.onvisibilitychange()`)
	jsEqual(t, hidden, "socketCount()", "2")

	connecting := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
	jsRun(t, connecting, "liveOnVisible()")
	jsEqual(t, connecting, "socketCount()", "1")

	again := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
	jsRun(t, again, `document.getElementById('half-life-input').value = 'unsaved'`)
	jsRun(t, again, "sockets[0].onopen()")
	jsRun(t, again, "sockets[0].onclose()")
	jsEqual(t, again, "fireNextTimer()", "1000")
	jsRun(t, again, "sockets[1].onopen()")
	jsEqual(t, again, "liveStatus()", "Reconnecting…")
	jsRun(t, again, `sockets[1].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="queue-live"><p class="empty">No pending print jobs.</p></div>'})})`)
	jsEqual(t, again, "liveStatus()", "Live")
	jsEqual(t, again, "statusText()", "Live")
	jsEqual(t, again, "halfLifeValue()", "unsaved")
	jsEqual(t, again, "queueText()", "No pending print jobs.")
}

func TestPrintersLiveScript(t *testing.T) {
	t.Run("socket url", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local:8889", livePrintersHTML)
		jsEqual(t, vm, "socketCount()", "1")
		jsEqual(t, vm, "socketURL(0)", "ws://buddy.local:8889/live?page=printers")

		secure := newLiveVM(t, "https:", "buddy.example", livePrintersHTML)
		jsEqual(t, secure, "socketURL(0)", "wss://buddy.example/live?page=printers")
	})

	t.Run("snapshot", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsEqual(t, vm, "statusText()", "Connecting…")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
		jsRun(t, vm, `document.getElementById('data-status').textContent = 'Data is stale'`)
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><p id="printers-empty">No printers.</p></div>')`)
		jsEqual(t, vm, "liveStatus()", "Live")
		jsEqual(t, vm, "statusText()", "Live")
		jsEqual(t, vm, "document.getElementById('live-status').className", "is-live")
		jsEqual(t, vm, "hasPrinter('aaa')", "no")
		jsEqual(t, vm, "hasPrinter('bbb')", "no")
		jsEqual(t, vm, "printersText()", "No printers.")
		jsEqual(t, vm, "dataStatusText()", "Data is stale")
		jsEqual(t, vm, "document.getElementById('queue-live') ? 'yes' : 'no'", "no")
	})

	t.Run("upsert", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: 'normal', before: 'aaa', html: '<article id="printer-ccc">C</article>'})`)
		jsEqual(t, vm, "printerMarks()", "printer-ccc,printer-aaa,printer-bbb")
		jsRun(t, vm, `liveApplyUpsert({id: 'ddd', section: '', before: '', html: '<article id="printer-ddd">D</article>'})`)
		jsEqual(t, vm, "printerMarks()", "printer-ccc,printer-aaa,printer-bbb,printer-ddd")
		jsRun(t, vm, `liveApplyUpsert({id: 'aaa', section: 'normal', before: '', html: '<article id="printer-aaa">Moved</article>'})`)
		jsEqual(t, vm, "printerMarks()", "printer-ccc,printer-bbb,printer-ddd,printer-aaa")
		jsEqual(t, vm, "document.getElementById('printer-aaa').textContent", "Moved")
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'upsert', id: 'eee', section: '', before: 'bbb', html: '<article id="printer-eee">E</article>'})})`)
		jsEqual(t, vm, "printerMarks()", "printer-ccc,printer-eee,printer-bbb,printer-ddd,printer-aaa")
		jsEqual(t, vm, "socketCount()", "1")
	})

	t.Run("remove", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsRun(t, vm, `liveApplyRemove('aaa')`)
		jsEqual(t, vm, "hasPrinter('aaa')", "no")
		jsEqual(t, vm, "printerMarks()", "printer-bbb")
		jsRun(t, vm, `liveApplyRemove('missing')`)
		jsEqual(t, vm, "printerMarks()", "printer-bbb")
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'remove', id: 'bbb'})})`)
		jsEqual(t, vm, "hasPrinter('bbb')", "no")
		jsEqual(t, vm, "printerMarks()", "")
	})

	t.Run("ready submit", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsRun(t, vm, `var running = {action: '/printers/ready', elements: [{name: 'id', value: 'bbb', type: 'hidden'}, {name: 'ready', value: 'on', type: 'hidden'}, {name: 'ready', value: 'on', type: 'checkbox', disabled: true}]};`)
		jsEqual(t, vm, "submitForm(running)", "prevented")
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchBody()", "id=bbb&ready=on")

		jsRun(t, vm, `document.getElementById('ready-aaa').className = 'ready-on'`)
		jsEqual(t, vm, "readyChecked('aaa')", "yes")
		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsEqual(t, vm, "fetchCount()", "2")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchMethod()", "POST")
		jsEqual(t, vm, "fetchType()", "application/x-www-form-urlencoded")
		jsEqual(t, vm, "fetchURL()", "/printers/ready")
		jsEqual(t, vm, "fetchBody()", "id=aaa&ready=on")
		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsEqual(t, vm, "fetchCount()", "2")
		jsRun(t, vm, `resolveFetch(422, 'Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error').textContent", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "readyChecked('aaa')", "no")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")

		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsRun(t, vm, `resolveFetch(422, 'invalid printer id')`)
		jsEqual(t, vm, "errorText()", "invalid printer id")
		jsEqual(t, vm, "readyChecked('aaa')", "no")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")

		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsRun(t, vm, `resolveFetch(422, 'invalid ready value')`)
		jsEqual(t, vm, "errorText()", "invalid ready value")
		jsEqual(t, vm, "readyChecked('aaa')", "no")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")

		jsRun(t, vm, `var readyInputs = document.getElementById('printer-aaa').querySelector('form').elements; for (var i = 0; i < readyInputs.length; i++) { if (readyInputs[i].name === 'ready') readyInputs[i].value = 'off'; }`)
		jsRun(t, vm, `document.getElementById('ready-aaa').className = 'ready-off'`)
		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsEqual(t, vm, "fetchBody()", "id=aaa&ready=off")
		jsRun(t, vm, `resolveFetch(422, 'Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error').textContent", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "readyChecked('aaa')", "yes")

		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "readyChecked('aaa')", "yes")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
		jsEqual(t, vm, "document.getElementById('queue-live') ? 'yes' : 'no'", "no")
	})

	t.Run("sticky error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsRun(t, vm, `liveSetActionError('Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsRun(t, vm, `liveApplyUpsert({id: 'ccc', section: '', before: 'aaa', html: '<article id="printer-ccc">C</article>'})`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "printerMarks()", "printer-ccc,printer-aaa,printer-bbb")
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div id="printers"><article id="printer-aaa">Alpha</article></div></div>')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "hasPrinter('bbb')", "no")
		jsEqual(t, vm, "statusText()", "Live")
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div class="error">poll failed</div><div id="printers"><article id="printer-aaa">Alpha</article></div></div>')`)
		jsEqual(t, vm, "errorText()", "poll failed")
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div id="printers"><article id="printer-aaa">Alpha</article></div></div>')`)
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "printerMarks()", "printer-aaa")
	})

	t.Run("data-status", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersHTML)
		jsEqual(t, vm, "dataStatusText()", "")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="printers-live"><div id="printers"><article id="printer-aaa">Alpha</article><article id="printer-bbb">Beta</article></div></div>'})})`)
		jsEqual(t, vm, "statusText()", "Live")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'data-status', text: 'Data is stale'})})`)
		jsEqual(t, vm, "dataStatusText()", "Data is stale")
		jsEqual(t, vm, "statusText()", "Live")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'data-status', text: ''})})`)
		jsEqual(t, vm, "dataStatusText()", "")
		jsEqual(t, vm, "statusText()", "Live")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
	})

	t.Run("reconnect", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local:8889", livePrintersHTML)
		jsRun(t, vm, "sockets[0].onopen()")
		jsRun(t, vm, `sockets[0].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="printers-live"><div id="printers"><article id="printer-aaa">Alpha</article><article id="printer-bbb">Beta</article></div></div>'})})`)
		jsEqual(t, vm, "statusText()", "Live")
		jsRun(t, vm, `liveSetActionError('Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsRun(t, vm, "sockets[0].onclose()")
		jsEqual(t, vm, "statusText()", "Reconnecting…")
		jsEqual(t, vm, "liveStatus()", "Reconnecting…")
		jsEqual(t, vm, "printerMarks()", "printer-aaa,printer-bbb")
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "pendingDelay()", "1000")
		jsEqual(t, vm, "fireNextTimer()", "1000")
		jsEqual(t, vm, "socketCount()", "2")
		jsEqual(t, vm, "socketURL(1)", "ws://buddy.local:8889/live?page=printers")
		jsRun(t, vm, "sockets[1].onopen()")
		jsRun(t, vm, `sockets[1].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="printers-live"><div id="printers"><article id="printer-ccc">C</article></div></div>'})})`)
		jsEqual(t, vm, "statusText()", "Live")
		jsEqual(t, vm, "printerMarks()", "printer-ccc")
		jsEqual(t, vm, "hasPrinter('aaa')", "no")
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsRun(t, vm, `sockets[1].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="printers-live"><div class="error">poll failed</div><div id="printers"><article id="printer-ddd">D</article></div></div>'})})`)
		jsEqual(t, vm, "errorText()", "poll failed")
		jsEqual(t, vm, "printerMarks()", "printer-ddd")
		jsEqual(t, vm, "statusText()", "Live")
		jsRun(t, vm, `sockets[1].onmessage({data: JSON.stringify({type: 'snapshot', html: '<div id="printers-live"><div id="printers"><article id="printer-ccc">C</article></div></div>'})})`)
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "printerMarks()", "printer-ccc")
	})
}

func TestPrintersPanelScript(t *testing.T) {
	t.Run("click card", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "panelTitle()", "")
		jsRun(t, vm, `click(document.getElementById('ready-aaa'))`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "panelTitle()", "")
		jsEqual(t, vm, "location.pathname", "/printers")
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "panelTitle()", "Alpha")
		jsEqual(t, vm, "panelBadge()", "Unmatched")
		jsEqual(t, vm, "templateTitle('aaa')", "Alpha")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("close", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `click(document.getElementById('printer-panel-close'))`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "location.pathname", "/printers")

		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `click(document.getElementById('printer-panel-backdrop'))`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "location.pathname", "/printers")

		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `pressKey('Escape')`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "panelTitle()", "Alpha")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("snapshot refresh", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div id="printers"><article class="printer" id="printer-aaa"><template id="panel-aaa"><div id="printer-panel-title">Alpha 2</div><span class="status-badge">Printing</span></template></article></div></div>')`)
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "panelTitle()", "Alpha 2")
		jsEqual(t, vm, "panelBadge()", "Printing")
		jsEqual(t, vm, "panelErrorText()", "keep me")
		jsEqual(t, vm, "templateTitle('aaa')", "Alpha 2")
		jsEqual(t, vm, "statusText()", "Live")
	})

	t.Run("snapshot drops printer", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div id="printers"><article class="printer" id="printer-bbb"><template id="panel-bbb"><div id="printer-panel-title">Beta</div></template></article></div></div>')`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "panelTitle()", "")
		jsEqual(t, vm, "document.getElementById('panel-aaa') ? 'yes' : 'no'", "no")
		jsEqual(t, vm, "statusText()", "Live")
	})

	t.Run("snapshot while closed", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `click(document.getElementById('printer-panel-close'))`)
		jsRun(t, vm, `liveApplySnapshot('<div id="printers-live"><div id="printers"><article class="printer" id="printer-aaa"><template id="panel-aaa"><div id="printer-panel-title">Alpha 2</div><span class="status-badge">Printing</span></template></article></div></div>')`)
		jsEqual(t, vm, "panelHidden()", "yes")
		jsEqual(t, vm, "panelTitle()", "Alpha")
		jsEqual(t, vm, "panelBadge()", "Unmatched")
		jsEqual(t, vm, "templateTitle('aaa')", "Alpha 2")
	})

	t.Run("queue snapshot", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsRun(t, vm, `liveApplySnapshot('<div id="queue-live"><p class="empty">No pending print jobs.</p></div>')`)
		jsEqual(t, vm, "queueText()", "No pending print jobs.")
		jsEqual(t, vm, "panelHidden()", "missing")
		jsEqual(t, vm, "halfLifeValue()", "2h")
		jsRun(t, vm, `click(document.getElementById('half-life-input'))`)
		jsRun(t, vm, `pressKey('Escape')`)
		jsEqual(t, vm, "queueText()", "No pending print jobs.")
		jsEqual(t, vm, "halfLifeValue()", "2h")
		jsEqual(t, vm, "panelHidden()", "missing")
	})

	t.Run("close clears error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		for _, closeJS := range []string{
			`click(document.getElementById('printer-panel-close'))`,
			`click(document.getElementById('printer-panel-backdrop'))`,
			`pressKey('Escape')`,
		} {
			jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
			jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
			jsRun(t, vm, closeJS)
			jsEqual(t, vm, "panelHidden()", "yes")
			jsEqual(t, vm, "panelErrorText()", "")
			jsEqual(t, vm, "location.pathname", "/printers")
		}
	})

	t.Run("panel form rejected", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersJobPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `liveSetActionError('ready stayed')`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `panelControlForm('pause-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "fetchURL()", "/printers/jobs/pause")
		jsEqual(t, vm, "fetchMethod()", "POST")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchBody()", "id=job-run")
		jsEqual(t, vm, "location.pathname", "/printers")
		jsRun(t, vm, `resolveFetch(422, 'Failed to pause print: rejected')`)
		jsEqual(t, vm, "panelErrorText()", "Failed to pause print: rejected")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("panel form success", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersJobPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `liveSetActionError('ready stayed')`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `panelControlForm('resume-print').submit()`)
		jsEqual(t, vm, "fetchURL()", "/printers/jobs/resume")
		jsEqual(t, vm, "fetchBody()", "id=job-run")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("stop confirm", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersJobPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `setConfirm(false)`)
		jsRun(t, vm, `panelControlForm('stop-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "0")
		jsEqual(t, vm, "confirmText()", "Cancel this job?")
		jsEqual(t, vm, "panelErrorText()", "keep me")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "panelTitle()", "Alpha")
		jsEqual(t, vm, "location.pathname", "/printers")

		jsRun(t, vm, `setConfirm(true)`)
		jsRun(t, vm, `panelControlForm('stop-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "fetchURL()", "/printers/jobs/cancel")
		jsEqual(t, vm, "fetchBody()", "id=job-run")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "confirmText()", "Cancel this job?")
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("ready form keeps banner", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrintersJobPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `document.getElementById('printer-aaa').querySelector('form').submit()`)
		jsEqual(t, vm, "fetchURL()", "/printers/ready")
		jsRun(t, vm, `resolveFetch(422, 'Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "panelErrorText()", "keep me")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error') ? 'yes' : 'no'", "yes")
	})

	t.Run("printer stop confirm", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterCommandPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `setConfirm(false)`)
		jsRun(t, vm, `panelControlForm('stop-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "0")
		jsEqual(t, vm, "confirmText()", "Stop the printer?")
		jsEqual(t, vm, "panelErrorText()", "keep me")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "location.pathname", "/printers")

		jsRun(t, vm, `setConfirm(false)`)
		jsRun(t, vm, `panelControlForm('pause-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "fetchURL()", "/printers/command")
		jsEqual(t, vm, "fetchBody()", "id=aaa&command=pause")
		jsEqual(t, vm, "confirmText()", "Stop the printer?")
		jsRun(t, vm, `resolveFetch(204, '')`)

		jsRun(t, vm, `setConfirm(true)`)
		jsRun(t, vm, `panelControlForm('stop-print').submit()`)
		jsEqual(t, vm, "fetchCount()", "2")
		jsEqual(t, vm, "fetchURL()", "/printers/command")
		jsEqual(t, vm, "fetchBody()", "id=aaa&command=stop")
		jsEqual(t, vm, "confirmText()", "Stop the printer?")
		jsEqual(t, vm, "panelHidden()", "no")
		jsEqual(t, vm, "location.pathname", "/printers")
	})

	t.Run("chamber light rejected", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterCommandPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `liveSetActionError('ready stayed')`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-body').getElementById('light-chamber').checked = true`)
		jsRun(t, vm, `panelControlForm('light-chamber').submit()`)
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "fetchURL()", "/printers/light")
		jsEqual(t, vm, "fetchBody()", "id=aaa&light=chamber&state=on")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsRun(t, vm, `resolveFetch(422, 'Failed to set chamber light: rejected')`)
		jsEqual(t, vm, "panelChamberChecked()", "no")
		jsEqual(t, vm, "panelErrorText()", "Failed to set chamber light: rejected")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")

		jsRun(t, vm, `var lightInputs = panelControlForm('light-chamber').elements; for (var i = 0; i < lightInputs.length; i++) { if (lightInputs[i].name === 'state') lightInputs[i].value = 'off'; }`)
		jsRun(t, vm, `document.getElementById('printer-panel-body').getElementById('light-chamber').checked = false`)
		jsRun(t, vm, `panelControlForm('light-chamber').submit()`)
		jsEqual(t, vm, "fetchBody()", "id=aaa&light=chamber&state=off")
		jsRun(t, vm, `resolveFetch(422, 'Failed to set chamber light: busy')`)
		jsEqual(t, vm, "panelChamberChecked()", "yes")
		jsEqual(t, vm, "panelErrorText()", "Failed to set chamber light: busy")
		jsEqual(t, vm, "errorText()", "ready stayed")

		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `var lightInputs = panelControlForm('light-chamber').elements; for (var i = 0; i < lightInputs.length; i++) { if (lightInputs[i].name === 'state') lightInputs[i].value = 'on'; }`)
		jsRun(t, vm, `document.getElementById('printer-panel-body').getElementById('light-chamber').checked = true`)
		jsRun(t, vm, `panelControlForm('light-chamber').submit()`)
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "panelChamberChecked()", "yes")
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")
	})

	t.Run("detached panel form", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterCommandPanelHTML)
		jsRun(t, vm, `location.pathname = '/printers'`)
		jsRun(t, vm, `liveSetActionError('ready stayed')`)
		jsRun(t, vm, `click(document.querySelector('.printer-name'))`)
		jsRun(t, vm, `document.getElementById('printer-panel-error').textContent = 'keep me'`)
		jsRun(t, vm, `var sent = panelControlForm('pause-print'); sent.submit(); sent.remove();`)
		jsRun(t, vm, `resolveFetch(422, 'Failed to pause printer: rejected')`)
		jsEqual(t, vm, "panelErrorText()", "Failed to pause printer: rejected")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")

		jsRun(t, vm, `var sent = panelControlForm('resume-print'); sent.submit(); sent.remove();`)
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "errorText()", "ready stayed")
		jsEqual(t, vm, "panelHidden()", "no")
	})

	t.Run("queue has no panel", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", liveQueueHTML)
		jsEqual(t, vm, "submitForm(document.getElementById('half-life'))", "prevented")
		jsRun(t, vm, `resolveFetch(422, 'Invalid half-life: abc')`)
		jsEqual(t, vm, "errorText()", "Invalid half-life: abc")
		jsEqual(t, vm, "panelHidden()", "missing")
		jsEqual(t, vm, "panelErrorText()", "")
		jsEqual(t, vm, "halfLifeValue()", "2h")
	})
}

func livePrinterPowerPage(ha string) string {
	attr := ""
	if ha != "" {
		attr = ` data-ha="` + ha + `"`
	}
	return `<body data-live-page="printers" data-live-root="printers-live">` +
		`<span id="live-status">Connecting…</span>` +
		`<span id="data-status"></span>` +
		`<span id="ha-error" hidden></span>` +
		`<div id="printers-live"` + attr + `><div id="printers">` +
		`<article class="printer" id="printer-aaa">` +
		`<form method="POST" action="/printers/power" onsubmit="return confirm('Turn off A01-P1S?')"><input type="hidden" name="id" value="aaa"><input type="hidden" name="state" value="off"><button type="submit" id="plug-aaa">off</button></form>` +
		`<form method="POST" action="/printers/power"><input type="hidden" name="id" value="aaa"><input type="hidden" name="state" value="on"><button type="submit" id="plug-on">on</button></form>` +
		`<form method="POST" action="/printers/ready"><input type="hidden" name="id" value="aaa"><input type="hidden" name="ready" value="on"><input id="ready-aaa" type="checkbox"></form>` +
		`</article></div></div></body>`
}

func printersSnapshotJS(ha string) string {
	return `liveApplySnapshot('<div id="printers-live" data-ha="` + ha + `"><div id="printers"><article id="printer-aaa">Alpha</article></div></div>')`
}

func TestLiveScriptPrinterPower(t *testing.T) {
	t.Run("confirm", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("up"))
		jsRun(t, vm, `setConfirm(false)`)
		jsRun(t, vm, `document.getElementById('plug-aaa').parentElement.submit()`)
		jsEqual(t, vm, "fetchCount()", "0")
		jsEqual(t, vm, "confirmText()", "Turn off A01-P1S?")
		jsEqual(t, vm, "haErrorHidden()", "yes")

		jsRun(t, vm, `setConfirm(true)`)
		jsRun(t, vm, `document.getElementById('plug-aaa').parentElement.submit()`)
		jsEqual(t, vm, "fetchCount()", "1")
		jsEqual(t, vm, "fetchURL()", "/printers/power")
		jsEqual(t, vm, "fetchMethod()", "POST")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchBody()", "id=aaa&state=off")
		jsEqual(t, vm, "confirmText()", "Turn off A01-P1S?")

		jsRun(t, vm, `resolveFetch(204, '')`)
		jsRun(t, vm, `setConfirm(false)`)
		jsRun(t, vm, `document.getElementById('plug-on').parentElement.submit()`)
		jsEqual(t, vm, "fetchCount()", "2")
		jsEqual(t, vm, "fetchURL()", "/printers/power")
		jsEqual(t, vm, "fetchMethod()", "POST")
		jsEqual(t, vm, "inlineHeader()", "1")
		jsEqual(t, vm, "fetchBody()", "id=aaa&state=on")
		jsEqual(t, vm, "confirmText()", "Turn off A01-P1S?")
	})

	t.Run("power error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("up"))
		jsRun(t, vm, `setConfirm(true)`)
		jsRun(t, vm, `document.getElementById('plug-aaa').parentElement.submit()`)
		jsRun(t, vm, `resolveFetch(422, 'Failed to set printer power: nope')`)
		jsEqual(t, vm, "haErrorText()", "Failed to set printer power: nope")
		jsEqual(t, vm, "haErrorHidden()", "no")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error') ? 'yes' : 'no'", "no")
		jsEqual(t, vm, "errorText()", "")
		jsEqual(t, vm, "pendingDelay()", "3000")
		jsEqual(t, vm, "pendingTimerID()", "1")

		jsRun(t, vm, `document.getElementById('plug-aaa').parentElement.submit()`)
		jsRun(t, vm, `resolveFetch(422, 'Failed to set printer power: busy')`)
		jsEqual(t, vm, "haErrorText()", "Failed to set printer power: busy")
		jsEqual(t, vm, "haErrorHidden()", "no")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error') ? 'yes' : 'no'", "no")
		jsEqual(t, vm, "pendingDelay()", "3000")
		jsEqual(t, vm, "pendingTimerID()", "2")

		jsEqual(t, vm, "fireNextTimer()", "3000")
		jsEqual(t, vm, "haErrorHidden()", "yes")
		jsEqual(t, vm, "haErrorText()", "")
		jsEqual(t, vm, "pendingDelay()", "")
	})

	t.Run("power success leaves ready error", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("up"))
		jsRun(t, vm, `document.getElementById('ready-aaa').parentElement.submit()`)
		jsRun(t, vm, `resolveFetch(422, 'Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error').textContent", "Failed to update printer ready: rejected")

		jsRun(t, vm, `setConfirm(true)`)
		jsRun(t, vm, `document.getElementById('plug-aaa').parentElement.submit()`)
		jsEqual(t, vm, "fetchURL()", "/printers/power")
		jsRun(t, vm, `resolveFetch(204, '')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error').textContent", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "haErrorHidden()", "yes")
		jsEqual(t, vm, "haErrorText()", "")
	})

	t.Run("ready error stays off the toast", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("up"))
		jsEqual(t, vm, "haErrorHidden()", "yes")
		jsEqual(t, vm, "haErrorText()", "")
		jsRun(t, vm, `document.getElementById('ready-aaa').parentElement.submit()`)
		jsRun(t, vm, `resolveFetch(422, 'Failed to update printer ready: rejected')`)
		jsEqual(t, vm, "errorText()", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "document.getElementById('printers-live').querySelector('.error').textContent", "Failed to update printer ready: rejected")
		jsEqual(t, vm, "haErrorHidden()", "yes")
		jsEqual(t, vm, "haErrorText()", "")
	})

	t.Run("startup down", func(t *testing.T) {
		vm := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("down"))
		jsEqual(t, vm, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, vm, "haErrorHidden()", "no")
		jsEqual(t, vm, "pendingDelay()", "3000")
		jsEqual(t, vm, "pendingTimerID()", "1")

		jsRun(t, vm, printersSnapshotJS("down"))
		jsEqual(t, vm, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, vm, "haErrorHidden()", "no")
		jsEqual(t, vm, "pendingDelay()", "3000")
		jsEqual(t, vm, "pendingTimerID()", "1")

		jsEqual(t, vm, "fireNextTimer()", "3000")
		jsEqual(t, vm, "haErrorHidden()", "yes")
		jsEqual(t, vm, "haErrorText()", "")
	})

	t.Run("snapshot down", func(t *testing.T) {
		up := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("up"))
		jsEqual(t, up, "haErrorHidden()", "yes")
		jsEqual(t, up, "haErrorText()", "")
		jsRun(t, up, printersSnapshotJS("up"))
		jsEqual(t, up, "haErrorHidden()", "yes")
		jsEqual(t, up, "haErrorText()", "")
		jsEqual(t, up, "pendingDelay()", "")

		jsRun(t, up, printersSnapshotJS("down"))
		jsEqual(t, up, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, up, "haErrorHidden()", "no")
		jsEqual(t, up, "pendingDelay()", "3000")
		jsEqual(t, up, "pendingTimerID()", "1")

		jsRun(t, up, printersSnapshotJS("down"))
		jsEqual(t, up, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, up, "pendingDelay()", "3000")
		jsEqual(t, up, "pendingTimerID()", "1")

		jsRun(t, up, printersSnapshotJS("up"))
		jsEqual(t, up, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, up, "pendingTimerID()", "1")

		jsRun(t, up, printersSnapshotJS("down"))
		jsEqual(t, up, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, up, "haErrorHidden()", "no")
		jsEqual(t, up, "pendingDelay()", "3000")
		jsEqual(t, up, "pendingTimerID()", "2")

		connecting := newLiveVM(t, "http:", "buddy.local", livePrinterPowerPage("connecting"))
		jsEqual(t, connecting, "haErrorHidden()", "yes")
		jsEqual(t, connecting, "haErrorText()", "")
		jsRun(t, connecting, printersSnapshotJS("connecting"))
		jsEqual(t, connecting, "haErrorHidden()", "yes")
		jsEqual(t, connecting, "haErrorText()", "")
		jsEqual(t, connecting, "pendingDelay()", "")

		jsRun(t, connecting, printersSnapshotJS("down"))
		jsEqual(t, connecting, "haErrorText()", "Home Assistant unreachable")
		jsEqual(t, connecting, "haErrorHidden()", "no")
		jsEqual(t, connecting, "pendingDelay()", "3000")
	})
}

func newLiveVM(t *testing.T, protocol, host, html string) *goja.Runtime {
	t.Helper()
	vm := goja.New()
	if _, err := vm.RunString(liveHarness); err != nil {
		t.Fatalf("harness: %v", err)
	}
	if err := vm.Set("pageProtocol", protocol); err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("pageHost", host); err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("pageHTML", html); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.RunString(`
		location.protocol = pageProtocol;
		location.host = pageHost;
		setDocumentHTML(pageHTML);
	`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := vm.RunString(liveScriptSource(t)); err != nil {
		t.Fatalf("live.js: %v", err)
	}
	return vm
}

func liveScriptSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("templates/live.js")
	if err != nil {
		t.Fatalf("read live.js: %v", err)
	}
	return string(b)
}

func jsRun(t *testing.T, vm *goja.Runtime, src string) {
	t.Helper()
	if _, err := vm.RunString(src); err != nil {
		t.Fatalf("%s: %v", src, err)
	}
}

func jsEqual(t *testing.T, vm *goja.Runtime, expr, want string) {
	t.Helper()
	v, err := vm.RunString(expr)
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	got := ""
	if v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
		got = v.String()
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", expr, got, want)
	}
}

const liveHarness = `
var location = {protocol: 'http:', host: 'buddy.local'};
var window = {};
var sockets = [];
var fetches = [];
var timers = [];
var nextTimerID = 1;
var root = new El('body');

function El(tag) {
  this.tag = tag || '';
  this.id = '';
  this.className = '';
  this.attrs = {};
  this.children = [];
  this.parent = null;
  this.value = '';
  this.name = '';
  this.type = '';
  this.action = '';
  this.text = '';
}

Object.defineProperty(El.prototype, 'tagName', {
  get: function() { return String(this.tag || '').toUpperCase(); }
});

Object.defineProperty(El.prototype, 'parentElement', {
  get: function() { return this.parent; }
});

function Event(type, init) {
  this.type = type;
  this.bubbles = !!(init && init.bubbles);
  this.cancelable = !!(init && init.cancelable);
  this.defaultPrevented = false;
  this.target = null;
}
Event.prototype.preventDefault = function() {
  this.defaultPrevented = true;
};

function HTMLFormElement() {
  El.call(this, 'form');
}
HTMLFormElement.prototype = Object.create(El.prototype);
HTMLFormElement.prototype.constructor = HTMLFormElement;
HTMLFormElement.prototype.submit = function() {};
function runOnSubmit(form, code) {
  var fn = new Function('confirm', 'return (function(){ ' + code + ' }).call(this);');
  return fn.call(form, confirm);
}

HTMLFormElement.prototype.dispatchEvent = function(ev) {
  if (!ev.target) ev.target = this;
  if (ev.type === 'submit' && !ev.defaultPrevented) {
    var code = this.getAttribute('onsubmit');
    if (code) {
      var result = runOnSubmit(this, code);
      if (result === false) ev.preventDefault();
    }
  }
  if (ev.bubbles && ev.type === 'submit' && typeof document.onsubmit === 'function') {
    document.onsubmit(ev);
    return !ev.defaultPrevented;
  }
  return El.prototype.dispatchEvent.call(this, ev);
};

El.prototype.dispatchEvent = function(ev) {
  if (!ev.target) ev.target = this;
  if (ev.bubbles && ev.type === 'click' && typeof document.onclick === 'function') document.onclick(ev);
  if (ev.bubbles && ev.type === 'keydown' && typeof document.onkeydown === 'function') document.onkeydown(ev);
  return !ev.defaultPrevented;
};

Object.defineProperty(El.prototype, 'textContent', {
  get: function() {
    if (this.tag === '#text') return this.text;
    if (!this.children.length) return this.text || '';
    var s = '';
    for (var i = 0; i < this.children.length; i++) s += this.children[i].textContent;
    return s;
  },
  set: function(v) {
    this.children = [];
    this.text = String(v);
  }
});

function escapeMarkup(s) {
  return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

function serializeAttrs(node) {
  var s = '';
  var attrs = node.attrs || {};
  var keys = Object.keys(attrs);
  for (var i = 0; i < keys.length; i++) {
    s += ' ' + keys[i] + '="' + escapeMarkup(attrs[keys[i]]).replace(/"/g, '&quot;') + '"';
  }
  return s;
}

function serializeHTML(node) {
  if (!node || node.tag === '#text') return escapeMarkup(node ? node.text : '');
  if (isVoid(node.tag)) return '<' + node.tag + serializeAttrs(node) + '>';
  var s = '<' + node.tag + serializeAttrs(node) + '>';
  if (node.children.length) {
    for (var i = 0; i < node.children.length; i++) s += serializeHTML(node.children[i]);
  } else if (node.text) {
    s += escapeMarkup(node.text);
  }
  return s + '</' + node.tag + '>';
}

Object.defineProperty(El.prototype, 'innerHTML', {
  get: function() {
    var s = '';
    for (var i = 0; i < this.children.length; i++) s += serializeHTML(this.children[i]);
    return s;
  },
  set: function(html) {
    var nodes = parseHTML(String(html));
    this.children = [];
    this.text = '';
    for (var i = 0; i < nodes.length; i++) {
      nodes[i].parent = this;
      this.children.push(nodes[i]);
    }
  }
});

Object.defineProperty(El.prototype, 'elements', {
  get: function() {
    if (this.tag !== 'form') return undefined;
    var list = [];
    function walk(node) {
      for (var i = 0; i < node.children.length; i++) {
        var child = node.children[i];
        if (child.tag === 'input' || child.tag === 'select' || child.tag === 'textarea' || child.tag === 'button') list.push(child);
        if (child.children) walk(child);
      }
    }
    walk(this);
    return list;
  }
});

El.prototype.matches = function(sel) {
  if (this.tag === '#text') return false;
  if (sel.charAt(0) === '.') return classHas(this, sel.slice(1));
  if (sel.charAt(0) === '#') return this.id === sel.slice(1);
  return this.tag === sel;
};

El.prototype.querySelector = function(sel) {
  return findMatch(this, sel);
};

El.prototype.getElementById = function(id) {
  if (this.id === id) return this;
  for (var i = 0; i < this.children.length; i++) {
    var child = this.children[i];
    if (!child.getElementById) continue;
    var found = child.getElementById(id);
    if (found) return found;
  }
  return null;
};

El.prototype.insertAdjacentHTML = function(position, html) {
  var nodes = parseHTML(html);
  if (position === 'beforebegin' || position === 'afterend') {
    var parent = this.parent;
    var idx = childIndex(parent, this);
    if (position === 'afterend') idx++;
    for (var i = 0; i < nodes.length; i++) {
      nodes[i].parent = parent;
      parent.children.splice(idx + i, 0, nodes[i]);
    }
    return;
  }
  if (position === 'afterbegin') {
    for (var j = nodes.length - 1; j >= 0; j--) {
      nodes[j].parent = this;
      this.children.unshift(nodes[j]);
    }
    return;
  }
  for (var k = 0; k < nodes.length; k++) {
    nodes[k].parent = this;
    this.children.push(nodes[k]);
  }
};

El.prototype.remove = function() {
  if (!this.parent) return;
  var idx = childIndex(this.parent, this);
  if (idx >= 0) this.parent.children.splice(idx, 1);
  this.parent = null;
};

El.prototype.getAttribute = function(name) {
  if (!this.attrs || !Object.prototype.hasOwnProperty.call(this.attrs, name)) return null;
  return this.attrs[name];
};

El.prototype.setAttribute = function(name, value) {
  var attrs = {};
  attrs[String(name).toLowerCase()] = String(value);
  applyAttrs(this, attrs);
};

El.prototype.removeAttribute = function(name) {
  name = String(name).toLowerCase();
  if (this.attrs) delete this.attrs[name];
  if (name === 'id') this.id = '';
  else if (name === 'class') this.className = '';
  else if (name === 'name') this.name = '';
  else if (name === 'value') this.value = '';
  else if (name === 'type') this.type = '';
  else if (name === 'action') this.action = '';
};

El.prototype.prepend = function(node) {
  if (typeof node === 'string') {
    var text = new El('#text');
    text.text = node;
    text.parent = this;
    this.children.unshift(text);
    return;
  }
  if (node.parent) node.remove();
  node.parent = this;
  this.children.unshift(node);
};

function classHas(el, name) {
  var parts = String(el.className || '').split(/\s+/);
  for (var i = 0; i < parts.length; i++) if (parts[i] === name) return true;
  return false;
}

function findMatch(node, sel) {
  var kids = node.children || [];
  for (var i = 0; i < kids.length; i++) {
    var child = kids[i];
    if (child.matches && child.matches(sel)) return child;
    var found = findMatch(child, sel);
    if (found) return found;
  }
  return null;
}

function childIndex(parent, child) {
  for (var i = 0; i < parent.children.length; i++) if (parent.children[i] === child) return i;
  return -1;
}

function isVoid(name) {
  return name === 'input' || name === 'img' || name === 'br' || name === 'hr' || name === 'meta' || name === 'link';
}

function decodeEntities(s) {
  return String(s).replace(/&(#x?[0-9a-fA-F]+|[a-zA-Z]+);/g, function(all, ent) {
    if (ent === 'amp') return '&';
    if (ent === 'lt') return '<';
    if (ent === 'gt') return '>';
    if (ent === 'quot') return '"';
    if (ent === 'apos') return "'";
    if (ent.charAt(0) === '#') {
      var hex = ent.charAt(1) === 'x' || ent.charAt(1) === 'X';
      var n = parseInt(ent.slice(hex ? 2 : 1), hex ? 16 : 10);
      if (!isNaN(n)) return String.fromCharCode(n);
    }
    return all;
  });
}

function readTag(html, i) {
  var j = html.indexOf('>', i);
  if (j < 0) j = html.length - 1;
  var raw = html.slice(i + 1, j);
  var selfClose = false;
  if (raw.length && raw.charAt(raw.length - 1) === '/') {
    selfClose = true;
    raw = raw.slice(0, -1);
  }
  var closing = false;
  if (raw.charAt(0) === '/') {
    closing = true;
    raw = raw.slice(1);
  }
  raw = raw.replace(/^\s+|\s+$/g, '');
  var nameEnd = 0;
  while (nameEnd < raw.length && raw.charAt(nameEnd) !== ' ' && raw.charAt(nameEnd) !== '\n' && raw.charAt(nameEnd) !== '\t') nameEnd++;
  var name = raw.slice(0, nameEnd).toLowerCase();
  var attrs = parseAttrs(raw.slice(nameEnd));
  return {name: name, attrs: attrs, end: j + 1, selfClose: selfClose, closing: closing};
}

function isAttrSpace(ch) {
  return ch === ' ' || ch === '\n' || ch === '\t' || ch === '\r';
}

function parseAttrs(rest) {
  var attrs = {};
  var i = 0;
  while (i < rest.length) {
    while (i < rest.length && isAttrSpace(rest.charAt(i))) i++;
    if (i >= rest.length) break;
    var start = i;
    while (i < rest.length && !isAttrSpace(rest.charAt(i)) && rest.charAt(i) !== '=') i++;
    var key = rest.slice(start, i).toLowerCase();
    if (!key) break;
    while (i < rest.length && isAttrSpace(rest.charAt(i))) i++;
    if (i < rest.length && rest.charAt(i) === '=') {
      i++;
      while (i < rest.length && isAttrSpace(rest.charAt(i))) i++;
      var val = '';
      var quote = i < rest.length ? rest.charAt(i) : '';
      if (quote === '"' || quote === "'") {
        i++;
        var end = rest.indexOf(quote, i);
        if (end < 0) end = rest.length;
        val = rest.slice(i, end);
        i = end < rest.length ? end + 1 : end;
      } else {
        var vstart = i;
        while (i < rest.length && !isAttrSpace(rest.charAt(i))) i++;
        val = rest.slice(vstart, i);
      }
      attrs[key] = val;
    } else {
      attrs[key] = '';
    }
  }
  return attrs;
}

function applyAttrs(el, attrs) {
  var keys = Object.keys(attrs);
  for (var i = 0; i < keys.length; i++) {
    var k = keys[i];
    var v = decodeEntities(attrs[k]);
    el.attrs[k] = v;
    if (k === 'id') el.id = v;
    else if (k === 'class') el.className = v;
    else if (k === 'name') el.name = v;
    else if (k === 'value') el.value = v;
    else if (k === 'type') el.type = v;
    else if (k === 'action') el.action = v;
  }
}

function parseAt(html, i, stopTag) {
  var nodes = [];
  while (i < html.length) {
    if (html.charAt(i) === '<') {
      if (html.substr(i, 4) === '<!--') {
        var comment = html.indexOf('-->', i);
        i = comment < 0 ? html.length : comment + 3;
        continue;
      }
      var tag = readTag(html, i);
      if (tag.closing) {
        if (stopTag && tag.name === stopTag) return {nodes: nodes, i: tag.end};
        return {nodes: nodes, i: i};
      }
      var el = tag.name === 'form' ? new HTMLFormElement() : new El(tag.name);
      applyAttrs(el, tag.attrs);
      i = tag.end;
      if (!tag.selfClose && !isVoid(tag.name)) {
        var inner = parseAt(html, i, tag.name);
        for (var c = 0; c < inner.nodes.length; c++) {
          inner.nodes[c].parent = el;
          el.children.push(inner.nodes[c]);
        }
        i = inner.i;
      }
      nodes.push(el);
      continue;
    }
    var next = html.indexOf('<', i);
    if (next < 0) next = html.length;
    var text = decodeEntities(html.slice(i, next));
    if (text) {
      var node = new El('#text');
      node.text = text;
      nodes.push(node);
    }
    i = next;
  }
  return {nodes: nodes, i: i};
}

function parseHTML(html) {
  return parseAt(html, 0, '').nodes;
}

function setDocumentHTML(html) {
  root.children = [];
  root.attrs = {};
  root.id = '';
  root.className = '';
  var nodes = parseHTML(html);
  var elements = [];
  for (var i = 0; i < nodes.length; i++) {
    if (nodes[i].tag !== '#text') elements.push(nodes[i]);
  }
  if (elements.length === 1 && elements[0].tag === 'body') {
    var body = elements[0];
    root.attrs = body.attrs || {};
    root.id = body.id;
    root.className = body.className;
    for (var c = 0; c < body.children.length; c++) {
      body.children[c].parent = root;
      root.children.push(body.children[c]);
    }
    return;
  }
  for (var j = 0; j < nodes.length; j++) {
    nodes[j].parent = root;
    root.children.push(nodes[j]);
  }
}

var document = {
  body: root,
  getElementById: function(id) { return root.getElementById(id); },
  querySelector: function(sel) { return findMatch(root, sel); },
  onsubmit: null,
  onclick: null,
  onkeydown: null,
  onvisibilitychange: null,
  visibilityState: 'visible'
};

function WebSocket(url) {
  this.url = url;
  this.readyState = 0;
  this.onopen = function() {};
  this.onmessage = function() {};
  this.onclose = function() {};
  sockets.push(this);
}

function fetch(url, opts) {
  var slot = {url: url, opts: opts};
  slot.promise = new Promise(function(resolve, reject) {
    slot.resolve = resolve;
    slot.reject = reject;
  });
  fetches.push(slot);
  return slot.promise;
}

function setTimeout(fn, delay) {
  var id = nextTimerID++;
  timers.push({id: id, fn: fn, delay: delay, cleared: false, fired: false});
  return id;
}

function clearTimeout(id) {
  for (var i = 0; i < timers.length; i++) if (timers[i].id === id) timers[i].cleared = true;
}

function socketCount() { return sockets.length; }
function socketURL(i) { return sockets[i].url; }
function fetchCount() { return fetches.length; }
function inlineHeader() { return fetches[fetches.length - 1].opts.headers['X-Buddy-Inline']; }
function fetchBody() { return fetches[fetches.length - 1].opts.body; }
function fetchMethod() { return fetches[fetches.length - 1].opts.method; }
function fetchType() { return fetches[fetches.length - 1].opts.headers['Content-Type']; }
function fetchURL() { return fetches[fetches.length - 1].url; }

function resolveFetch(status, body) {
  fetches[fetches.length - 1].resolve({
    status: status,
    text: function() { return Promise.resolve(body); }
  });
}

function pendingDelay() {
  for (var i = 0; i < timers.length; i++) {
    if (!timers[i].cleared && !timers[i].fired) return String(timers[i].delay);
  }
  return '';
}

function fireNextTimer() {
  for (var i = 0; i < timers.length; i++) {
    var timer = timers[i];
    if (!timer.cleared && !timer.fired) {
      timer.fired = true;
      timer.fn();
      return String(timer.delay);
    }
  }
  return '';
}

function submitForm(form) {
  var ev = {target: form, defaultPrevented: false};
  ev.preventDefault = function() { ev.defaultPrevented = true; };
  document.onsubmit(ev);
  return ev.defaultPrevented ? 'prevented' : 'open';
}

function tbodyMarks() {
  var tbody = document.getElementById('queue-live').querySelector('tbody');
  if (!tbody) return '';
  var marks = [];
  for (var i = 0; i < tbody.children.length; i++) {
    var el = tbody.children[i];
    if (el.tag === '#text') continue;
    if (el.id) marks.push(el.id);
    else if (el.matches('.section-divider')) marks.push('divider');
  }
  return marks.join(',');
}

function pageRoot() {
  var id = 'queue-live';
  var body = document.body;
  if (body && body.getAttribute) {
    var attr = body.getAttribute('data-live-root');
    if (attr) id = attr;
  }
  return document.getElementById(id);
}

function errorText() {
  var live = pageRoot();
  if (!live) return '';
  var el = live.querySelector('.error');
  if (!el) return '';
  return el.textContent;
}

function halfLifeValue() { return document.getElementById('half-life-input').value; }
function statusText() { return document.getElementById('live-status').textContent; }
function dataStatusText() { return document.getElementById('data-status').textContent; }
function nextPrinterText() { return document.getElementById('next-printer').textContent; }
function queueText() { return document.getElementById('queue-live').textContent; }
function hasJob(id) { return document.getElementById('job-' + id) ? 'yes' : 'no'; }

function printerMarks() {
  var grid = document.getElementById('printers');
  if (!grid) return '';
  var marks = [];
  for (var i = 0; i < grid.children.length; i++) {
    var el = grid.children[i];
    if (el.tag === '#text') continue;
    if (el.id) marks.push(el.id);
  }
  return marks.join(',');
}

function hasPrinter(id) { return document.getElementById('printer-' + id) ? 'yes' : 'no'; }

function readyChecked(id) {
  var el = document.getElementById('ready-' + id);
  if (!el) return 'no';
  var cls = el.className ? String(el.className) : '';
  if (cls.indexOf('ready-on') >= 0) return 'yes';
  if (cls.indexOf('ready-off') >= 0) return 'no';
  return el.checked ? 'yes' : 'no';
}

function printersText() {
  var live = document.getElementById('printers-live');
  return live ? live.textContent : '';
}

function click(el) {
  var ev = new Event('click', {bubbles: true, cancelable: true});
  el.dispatchEvent(ev);
  return 'clicked';
}

function pressKey(key) {
  var ev = new Event('keydown', {bubbles: true});
  ev.key = key;
  if (typeof document.onkeydown === 'function') document.onkeydown(ev);
  return ev.key;
}

function panelHidden() {
  var panel = document.getElementById('printer-panel');
  if (!panel) return 'missing';
  return panel.getAttribute('hidden') !== null ? 'yes' : 'no';
}

function panelTitle() {
  var heading = document.getElementById('printer-panel-heading');
  var title = heading && heading.getElementById ? heading.getElementById('printer-panel-title') : null;
  if (title) return title.textContent;
  var body = document.getElementById('printer-panel-body');
  if (!body || !body.getElementById) return '';
  title = body.getElementById('printer-panel-title');
  return title ? title.textContent : '';
}

function panelBadge() {
  var heading = document.getElementById('printer-panel-heading');
  var badge = heading && heading.querySelector ? heading.querySelector('.status-badge') : null;
  if (badge) return badge.textContent;
  var body = document.getElementById('printer-panel-body');
  if (!body || !body.querySelector) return '';
  badge = body.querySelector('.status-badge');
  return badge ? badge.textContent : '';
}

function panelErrorText() {
  var err = document.getElementById('printer-panel-error');
  return err ? err.textContent : '';
}

function panelChamberChecked() {
  var body = document.getElementById('printer-panel-body');
  var el = body && body.getElementById ? body.getElementById('light-chamber') : null;
  return el && el.checked ? 'yes' : 'no';
}

function templateTitle(id) {
  var tpl = document.getElementById('panel-' + id);
  if (!tpl || !tpl.getElementById) return '';
  var title = tpl.getElementById('printer-panel-title');
  return title ? title.textContent : '';
}

var confirmAnswer = true;
var confirmMessages = [];
function confirm(message) {
  confirmMessages.push(String(message));
  return confirmAnswer;
}
window.confirm = confirm;

function setConfirm(answer) { confirmAnswer = !!answer; }
function confirmText() {
  return confirmMessages.length ? confirmMessages[confirmMessages.length - 1] : '';
}

function panelControlForm(id) {
  var body = document.getElementById('printer-panel-body');
  var el = body && body.getElementById ? body.getElementById(id) : null;
  var node = el;
  while (node && node.tag !== 'form') node = node.parentElement;
  return node;
}

function haErrorText() {
  var el = document.getElementById('ha-error');
  return el ? el.textContent : '';
}

function haErrorHidden() {
  var el = document.getElementById('ha-error');
  if (!el) return 'missing';
  return el.getAttribute('hidden') !== null ? 'yes' : 'no';
}

function pendingTimerID() {
  for (var i = 0; i < timers.length; i++) {
    if (!timers[i].cleared && !timers[i].fired) return String(timers[i].id);
  }
  return '';
}
`
