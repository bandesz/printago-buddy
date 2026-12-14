# Testing strategy

The project is a Go daemon. Tests stay in `go test`. Page HTML uses `httptest` and the existing printers and queue fixtures. There is no browser runner.

Domain skills: none.

| Flow | Test |
|---|---|
| Flow 1 step 1, MQTT keeps `partBuild` | `TestStoreApplyPrintJobKeepsPartBuild` |
| Flow 1 step 2, the loop does not read MQTT-backed collections | `TestStoreRefreshLoop` |
| Flow 2 step 1, pending read updates `partBuild` | `TestStoreRefreshPrintJobsReplacesWhenQuiet` |
| Flow 2 step 2, a job that left pending keeps `partBuild` until a later message or snapshot | `TestStoreActivePrintJobsStatusMembership` (`printing changes upsert`) and `TestStoreApplyPrintJobKeepsPartBuild` |
| Flow 2, failed pending read keeps rows and does not notify | `TestStoreRefreshLoopFailureSkipsOnChange` |
| Flow 3 steps 1 and 2, progress from printer-stats | `TestPrintersPageRunningJob` |
| Flow 3 steps 3 and 4, and the empty `errorMessage` path | `TestClassify`, `TestErrorOverlay`, `TestPrintersPageErrorOverlay` |
| Flow 4 steps 1 and 2 | `TestStoreDataStatus` and `TestQueuePageDataStatusStale` |
| Flow 4 step 2 on `/printers` | `TestPrintersPageDataStatusStale` |
| Flow 4 step 3, text clears | `TestStoreRefreshLoopStatusAnnouncesTextChange` |
| Flow 4, snapshot still in flight counts as down | `TestStoreDataStatus` |
| Flow 4, failed reconnect snapshot leaves the line empty | `TestStoreDataStatus` |
| Flow 5 step 1 | `TestStoreDataStatusEmptyUntilEachCollectionSucceeds` |
| Flow 5 step 2, snapshot skips telemetry | `TestStoreConnected` and `TestStoreTelemetry` |

`TestPrintersPageLocalPrint` covers a local print whose progress comes from the printer-stat.

## Coverage

Checked when batch 3 task 3.1 is done. No flow is deferred.

- [x] Flow 1 — MQTT update, quiet connection stays fresh, no collection GET
- [x] Flow 2 — pending `partBuild` updates; a failed read keeps rows
- [x] Flow 3 — printer-stats progress; failed job overlay; paused job stays running
- [x] Flow 4 — down for a minute shows `Data is stale`; a committed snapshot clears it
- [x] Flow 5 — cold start stays empty until the snapshot; the snapshot skips telemetry
