# Testing strategy

The project is a Go daemon. Tests stay in `go test`. Queue HTML and posts use `httptest`. The socket uses a WebSocket client. The page script uses `github.com/dop251/goja`. There is no browser runner and no Phoenix or Ash test skill.

Domain skills: none.

| Flow | Test |
|---|---|
| Flow 1 step 1 | `TestQueuePageDataStatusFresh` |
| Flow 1 step 2, `#data-status` stays empty after the socket opens | `TestLiveScriptDataStatus` |
| Flow 1, socket never connects | `TestLiveScriptStaysConnecting` |
| Flow 2 step 1, filament and preview unchanged | `TestStoreApplyPrintJobKeepsPartBuild` and `TestLiveHubApplyPrintJob` |
| Flow 2 DELETE | `TestStoreApplyPrintJobDelete` |
| Flow 3 step 2, buffer applied after the snapshot | `TestStoreConnectedAppliesBufferAfterSnapshot` |
| Flow 3, snapshot failure keeps rows | `TestStoreSnapshotFailureKeepsRows` |
| Flow 4 step 1, failed refresh keeps rows | `TestStoreRefreshFailureKeepsRows` |
| Flow 4 step 2 | `TestQueuePageDataStatusStale` and `TestLiveHubDataStatusFrame` |
| Flow 4 step 3 | `TestLiveHubDataStatusClears` |
| Flow 4, never loaded | `TestQueuePageJobLoadError` |
| Flow 5 step 1 | `TestQueuePageDataStatusEmptyQueue` |
| Flow 5 step 2 | `TestStoreDataStatus` and `TestQueuePageDataStatusStale` |

`TestLivePageQuery` still covers `page=printers`. Existing live-updates form tests stay green.

## Coverage

Checked in the last task of batch 3. No flow is deferred.

- [ ] Flow 1 — fresh page, empty `#data-status`, still empty once `Live`
- [ ] Flow 2 — MQTT upsert keeps `partBuild`; DELETE removes that id
- [ ] Flow 3 — buffer applies after the snapshot; a failed snapshot keeps rows
- [ ] Flow 4 — failed refresh keeps rows; stale text appears and clears; a never-loaded page stays the load error
- [ ] Flow 5 — empty queue, then stale text
