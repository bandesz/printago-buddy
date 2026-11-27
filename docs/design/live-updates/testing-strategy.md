# Testing strategy

The project is a Go daemon. Queue behaviour is covered by `httptest` in `internal/web/queue_page_test.go`. This design uses that style for HTML and posts, a WebSocket client for frames, and `github.com/dop251/goja` for the page script. There is no browser runner and no Phoenix or Ash test skill.

Domain skills: none.

The script functions in `architecture.md` are the ones the goja tests call, against a document stub that implements `getElementById`, `querySelector`, `insertAdjacentHTML`, `remove`, and `prepend`.

| Flow | Test |
|---|---|
| Flow 1 | `TestQueuePageGoesLive` |
| Flow 1, socket never connects | `TestLiveScriptStaysConnecting` |
| Flow 2 steps 1–3 and 5 | `TestLiveHubJobUpsertAndRemove` |
| Flow 2 step 4 | `TestLiveHubFilamentUpsert` |
| Flow 2 plan error | `TestLiveHubPlanErrorSnapshot` |
| Flow 3 success and second click | `TestPrioritizeInline` |
| Flow 3 invalid id and save failure | `TestPrioritizeInlineRejected` |
| Flow 4 success, dismiss is the confirm attribute, both sockets | `TestCancelInline` |
| Flow 4 rejection and invalid id | `TestCancelInlineRejected` |
| Flow 5 and Flow 6 | `TestSmartQueueInline` |
| Flow 7 | `TestHalfLifeInline` |
| Flow 8 | `TestLiveScriptReconnect` |
| Flow 9 | `TestLiveHubEmptySnapshot` |
| Flow 10 step 1 | `TestQueuePageJobLoadError` |
| Flow 10 step 2 | `TestLiveHubLoadErrorThenRecovery` |
| Header absent still redirects | `TestSmartQueuePost`, `TestPrioritizePost`, `TestQueueHalfLife` |

`TestLiveSocketSurvivesWriteTimeout` covers the 15-second silence rule on `GET /live`. `TestLivePageQuery` covers `page=printers`.

Unit coverage lives in the batch 1 and batch 2 verify commands: session config, message classify, `Invalidate`, coalesce, `Diff`, the plan listener, and `PrinterStats`.
