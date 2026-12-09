# Testing strategy

The project is a Go daemon. Tests stay in `go test`. Queue HTML and posts use `httptest`. The socket uses a WebSocket client. The page script uses `github.com/dop251/goja`. There is no browser runner and no Phoenix or Ash test skill.

Domain skills: none.

| Flow | Test |
|---|---|
| Flow 1 step 1 | `TestQueuePageDataStatusFresh` |
| Flow 1 step 2, `#data-status` stays empty after the socket opens | `TestLiveScriptDataStatus` |
| Flow 1, socket never connects | `TestLiveScriptStaysConnecting` |
| Flow 1, startup poll before the snapshot | `TestPollNotLoadedSkipsPublish` |
| Flow 2 step 1, filament and preview unchanged | `TestStoreApplyPrintJobKeepsPartBuild` and `TestLiveHubApplyPrintJob` |
| Flow 2 DELETE | `TestStoreApplyPrintJobDelete` |
| Flow 3 step 2, buffer applied after the snapshot | `TestStoreConnectedAppliesBufferAfterSnapshot` |
| Flow 3, empty buffer notifies | `TestStoreConnectedEmptyBufferCallsOnChange` |
| Flow 3, refresh started before the snapshot does not write | `TestStoreRefreshStartedBeforeSnapshotCommitDoesNotWrite` |
| Flow 3, snapshot failure keeps rows | `TestStoreSnapshotFailureKeepsRows` |
| Flow 4 step 1, failed refresh keeps rows | `TestStoreRefreshFailureKeepsRows` |
| Flow 4 step 2 | `TestQueuePageDataStatusStale` and `TestLiveHubDataStatus` |
| Flow 4 step 3 | `TestStoreRefreshLoopStatusAnnouncesTextChange` and `TestLiveHubDataStatus` |
| Flow 4, never loaded | `TestQueuePageJobLoadError` |
| Flow 5 step 1 | `TestQueuePageDataStatusEmptyQueue` |
| Flow 5 step 2 | `TestStoreDataStatusStaleWhenClockExceedsInterval` and `TestQueuePageDataStatusStale` |

`TestLivePageQuery` covers an unknown page. [printers-page](../printers-page/) changes that unknown example from `page=printers` to `page=other`. Existing live-updates form tests stay green.

## Coverage

Checked in the last task of batch 3. No flow is deferred.

- [x] Flow 1 — fresh page, empty `#data-status`, still empty once `Live`
- [x] Flow 2 — MQTT upsert keeps `partBuild`; DELETE removes that id
- [x] Flow 3 — buffer applies after the snapshot; a failed snapshot keeps rows
- [x] Flow 4 — failed refresh keeps rows; stale text appears and clears; a never-loaded page stays the load error
- [x] Flow 5 — empty queue, then stale text
