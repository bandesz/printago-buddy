# Testing strategy

The project is a Go daemon. Queue behaviour is covered by `httptest` in `internal/web/queue_page_test.go`. This design uses that style for HTML and posts, a WebSocket client for frames, and `github.com/dop251/goja` for the page script. There is no browser runner and no Phoenix or Ash test skill.

Domain skills: none.

The script functions in `architecture.md` are the ones the goja tests call, against a document stub that implements `getElementById`, `querySelector`, `insertAdjacentHTML`, `remove`, and `prepend`.

| Flow | Test |
|---|---|
| Flow 1 step 1 | `TestQueuePageGoesLive` |
| Flow 1 step 2, status becomes `Live` | `TestLiveScript` |
| Flow 1, socket never connects | `TestLiveScriptStaysConnecting` |
| Flow 2 steps 1 and 5 | `TestLiveHubJobUpsertAndRemove` |
| Flow 2 steps 2 and 3, later frame assignment cell (`class="assignment"`) for a printer name and `Waiting for a printer` | `TestPrioritizeInline` |
| Flow 2 step 4 | `TestLiveHubFilamentUpsert` |
| Flow 2 plan error | `TestLiveHubPlanErrorSnapshot` |
| Flow 3 success and second click | `TestPrioritizeInline` |
| Flow 3 invalid id and save failure | `TestPrioritizeInlineRejected` |
| Flow 4 success, dismiss is the confirm attribute, both sockets | `TestCancelInline` |
| Flow 4 rejection and invalid id | `TestCancelInlineRejected` |
| Flow 5 and Flow 6 | `TestSmartQueueInline` |
| Flow 7 HTTP result | `TestHalfLifeInline` |
| Flow 7 saved text and unsaved text surviving a row update | `TestLiveScript` |
| Flow 8 | `TestLiveScriptReconnect` |
| Flow 9 | `TestLiveHubEmptySnapshot` |
| Flow 10 step 1 | `TestQueuePageJobLoadError` |
| Flow 10 step 2 | `TestLiveHubLoadErrorThenRecovery` |
| Header absent still redirects | `TestSmartQueuePost`, `TestPrioritizePost`, `TestQueueHalfLife` |

`TestLiveSocketSurvivesWriteTimeout` covers the 15-second silence rule on `GET /live`. `TestLivePageQuery` covers an unknown page. [printers-page](../printers-page/) changes that unknown example from `page=printers` to `page=other`.

Unit coverage lives in the batch 1 and batch 2 verify commands: session config, message classify, `Invalidate`, coalesce, `Diff`, the plan listener, and `PrinterStats`.

## Coverage

Every row has a passing test. No flow is deferred.

- [x] Flow 1 — open `/queue`, become `Live`, stay `Connecting…` if the socket never opens
- [x] Flow 2 — upsert, remove, filament cell, plan-error snapshot
- [x] Flow 3 — prioritize, second click, invalid id, save failure
- [x] Flow 4 — cancel, confirm text, both sockets, rejection, invalid id, aborted request
- [x] Flow 5 and Flow 6 — smart queue on and off, including the snapshot after `204`
- [x] Flow 7 — half-life save, invalid value, unsaved text across a row update
- [x] Flow 8 — reconnect backoff and immediate connect when the document is visible
- [x] Flow 9 — empty queue snapshot
- [x] Flow 10 — first load error, later recovery, other resource load errors keep prior rows
- [x] Header absent — `TestSmartQueuePost`, `TestPrioritizePost`, and `TestQueueHalfLife` still `303`
