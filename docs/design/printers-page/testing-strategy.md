# Testing strategy

The project is a Go daemon. The queue page is covered by `httptest` against the rendered HTML in `internal/web/queue_page_test.go`. The printers page uses that same style. There is no browser runner and no Phoenix or Ash test skill.

Unit tests cover colour, time and percent text, preview edges, and next-job selection before the page is wired. HTTP tests cover each user flow, including the ready-post error paths. UI and those HTTP tests ship in batch 3.

| Flow | Test |
|---|---|
| Flow 1 | `TestPrintersPageOrdersByNameAndReloads` |
| Flow 1 on `/queue` | `TestQueuePageNavListsPrintersFirst` |
| Flow 2 | `TestPrintersPageRunningJob` |
| Flow 3 | `TestPrintersPageSmartQueueAssignment` |
| Flow 4 | `TestPrintersPageSharedNextJobIgnoresBuildPlate` |
| Flow 5 | `TestPrintersPageUnmatched` |
| Flow 6 | `TestPrintersPageOffline` |
| Flow 7 | `TestPrintersPageErrorOverlay` |
| Flow 8 success and disabled | `TestPrintersReadyToggle` |
| Flow 8 rejected, invalid id, invalid ready, GET 405 | `TestPrintersReadyToggleRejected` |
| Flow 9 step 1 | `TestPrintersPageEmpty` |
| Flow 9 step 2 | `TestPrintersPagePrinterLoadError` |
| Flow 9 step 3 | `TestPrintersPageJobLoadError` |
| Flow 9 step 4 | `TestPrintersPageTelemetryError` |
| Slots, materials, variants early return | `TestPrintersPageCatalogLoadError` |
| Match failure | `TestPrintersPageMatchError` |

Unit coverage lives in the batch 1 and batch 2 verify commands: printer field decoding, confirm-ready, job reads, telemetry parsing, `Classify`, `FormatPercent`, `FormatTimeLeft`, `ErrorOverlay`, `PreviewEdges`, and `NextJobs`.
