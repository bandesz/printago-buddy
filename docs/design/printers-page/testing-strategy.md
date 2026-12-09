# Testing strategy

The project is a Go daemon. The queue page is covered by `httptest`, a WebSocket client, and `github.com/dop251/goja`. The printers page uses that same style. There is no browser runner and no Phoenix or Ash test skill.

Unit tests cover colour, time and percent text, preview edges, and next-job selection before the page is wired. Store tests cover the active-job map, the ready hold, and the telemetry cache. HTTP tests cover each user flow, including the ready-post error paths. Socket tests cover printer frames and prove a queue socket does not receive them. UI and those HTTP tests ship in batch 3. Every test named below exists, and those tests passed with `go test ./... -count=1`.

| Flow | Test |
|---|---|
| Flow 1 | `TestPrintersPageOrdersByName` |
| Flow 1 on `/queue` | `TestQueuePageNavListsPrintersFirst` |
| Flow 1 socket | `TestPrintersLiveSnapshot` |
| Flow 1, socket never connects | `TestLiveScriptStaysConnecting` |
| Flow 2 | `TestPrintersPageRunningJob` |
| Flow 3 | `TestPrintersPageSmartQueueAssignment` |
| Flow 4 | `TestPrintersPageSharedNextJobIgnoresBuildPlate` |
| Flow 4, same match key | `TestPrintersPageMatchKeySkipsSecondCall` |
| Flow 5 | `TestPrintersPageUnmatched` |
| Flow 6 | `TestPrintersPageOffline` |
| Flow 7 | `TestPrintersPageErrorOverlay` |
| Flow 8 success and disabled | `TestPrintersReadyToggle` |
| Flow 8 rejected, invalid id, invalid ready, GET 405, header absent | `TestPrintersReadyToggleRejected` |
| Flow 8 hold across a stale printer replace | `TestStoreConfirmPrinterReady` |
| Flow 9 step 1 | `TestPrintersPageEmpty` |
| Flow 9 step 2 | `TestPrintersPagePrinterLoadError` |
| Flow 9 step 3 | `TestPrintersPageJobLoadError` |
| Flow 9 step 4 | `TestPrintersPageRunningJob` |
| Flow 9 step 5 | `TestPrintersLiveLoadErrorThenRecovery` |
| Slots, materials, variants first error | `TestPrintersPageCatalogLoadError` |
| Match failure | `TestPrintersPageMatchError` |
| Flow 10 | `TestPrintersLiveUpsertAndRemove` |
| Flow 11 | `TestPrintersPageDataStatusStale` and `TestPrintersLiveDataStatus` |
| Flow 12 | `TestLiveScriptReconnect` and `TestPrintersLiveScript` |

`TestLivePageQuery` changes its unknown page from `page=printers` to `page=other`. `TestQueuePageGoesLive` still opens `/live?page=queue`.

Unit coverage lives in the batch 1 and batch 2 verify commands: printer field decoding, confirm-ready, the active-job map, telemetry parsing, `Classify`, `FormatPercent`, `FormatTimeLeft`, `ErrorOverlay`, `PreviewEdges`, and `NextJobs`.
