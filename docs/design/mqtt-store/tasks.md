# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. UI tests are `httptest`, a WebSocket client, and goja, as `testing-strategy.md` describes.

## Batch 1: Store and apply
**Status:** done
**Scope:** The store, MQTT apply, the snapshot, and a queue row update from an applied job. Excludes: the background refresh loops, `#data-status`, and deleting `CachingClient`.

### Task 1.1: Apply print-job messages
**Status:** done — `48e7b6b`
- Files: Create `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 2
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreApplyPrintJob'`
- Acceptance:
  - An UPDATE `entities` object for `job1` with `partName` `hook`, `queueOrder` `2`, and no `partBuild`, `buildThumbnailUri`, or `thumbnailUri` key replaces `partName` and `queueOrder` and keeps the stored `partBuild`, `buildThumbnailUri`, and `thumbnailUri`
  - A present `partBuild` of null clears the stored `partBuild`. A present `buildThumbnailUri` or `thumbnailUri` of null clears that stored URI
  - An UPDATE with empty `entities` and `changes.job1.label.new` of `b` sets the label and keeps `partBuild`, `buildThumbnailUri`, and `thumbnailUri`
  - A DELETE with `entities.job1` removes `job1` and leaves `job2`
  - A DELETE with empty `entities` and `changes.job1` removes `job1`
  - `PreviewURI` reads the kept thumbnail fields (`internal/printago/types.go`). `effectiveMaterialAssignments` reads the kept `partBuild` (`internal/web/matcher.go`)
- Out of scope: Printers, the snapshot, the hub
- Domain skills: none

### Task 1.2: Apply the other collections and drop bad messages
**Status:** done — `a41efb6`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreApplyOther|TestStoreApplyDrop'`
- Acceptance:
  - INSERT or UPDATE upserts a printer, slot, material, variant, and part assignment by id
  - A part assignment with an empty `partId` is not stored
  - DELETE removes that id from its collection only
  - `action` `PATCH`, a `print_jobs` body on the printers topic, empty bytes, and `{` leave the previous row in place
  - A dropped message is logged with the topic and the reason, and the log does not include the body
  - A dropped message does not change `mqttAt`
  - An apply that changes a row sets that collection's `mqttAt` to the injected `now`
- Out of scope: REST snapshot, getters used by the web server
- Domain skills: none

### Task 1.3: REST snapshot while apply is paused
**Status:** done — `eb83707`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 3
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreSnapshot'`
- Acceptance:
  - `Connected` reads printers, slots, materials, variants, print jobs, and part assignments for the job part ids through the inner client
  - Each successful collection replaces the stored rows and sets `restAt`. A successful print-job read also sets `partBuildAt`
  - A failed printers read keeps the previous printers and the previous `restAt`
  - A generation change during the read does not write and leaves apply paused
  - The smart-queue scheduler type is not called
- Out of scope: Draining the buffer, `DataStatusText`
- Domain skills: none

### Task 1.4: Buffer, then apply after the snapshot
**Status:** done — `180e6a5`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 3
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreConnected|TestStoreConnectionLost'`
- Acceptance:
  - Messages enqueued before `Connected` and during its REST read are applied after the snapshot, in enqueue order
  - A job field from that buffer wins over the snapshot field. The snapshot `partBuild`, `buildThumbnailUri`, and `thumbnailUri` remain when the buffer message omits those keys
  - `ConnectionLost` pauses apply. A message enqueued while paused is not visible from the getter until the next `Connected` finishes
  - When `Connected` commits and the buffer is empty, `OnChange` runs once. When the buffer is not empty, `OnChange` runs once the apply loop has been idle for the injected coalesce duration. It does not run while paused, and a generation change does not call it
- Out of scope: The real MQTT dial, the HTML page
- Domain skills: none

### Task 1.5: Getters and cancel
**Status:** done — `922da9f`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreGet|TestStoreCancel'`
- Acceptance:
  - Before the first attempt, getters return `print jobs not loaded`, `printers not loaded`, `printer slots not loaded`, `materials not loaded`, or `material variants not loaded`
  - After a failed first attempt, the getter returns that REST error
  - After a success, a later failed refresh still returns the stored copy and a nil error
  - Mutating a returned print job, its `PartBuild`, its maps, or a slice element does not change the next getter result
  - `GetPartMaterialAssignments` for an unknown part returns an empty slice and a nil error
  - `CancelPrintJob` removes the id only when the inner client returns nil. A non-nil error leaves the job. `partBuildAt` is unchanged
  - `GetStoreSettings` and `RunQueue` call the inner client and do not change stored jobs
- Out of scope: The queue template
- Domain skills: none

### Task 1.6: Session feeds the store
**Status:** done — `61d75ac`
- Files: Modify `internal/realtime/session.go`, `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -count=1 -run 'TestSession|TestBrokerTLSConfig'`
- Acceptance:
  - `BrokerTLSConfig` has `InsecureSkipVerify` true, and `clientOptions` uses it
  - After subscribe, a connect calls `Store.Connected`. A connection loss calls `Store.ConnectionLost`
  - An entity payload is passed to `Store.Enqueue` with its topic. The session does not call `Invalidate` or a refetch function
  - A printer-stats payload still replaces that printer's stat and is not enqueued
  - `stores/{storeId}/entities/parts` is not enqueued
  - Writers of the old refetch path are the session entity handler and `fireRefetch`. Readers were `CachingClient.Invalidate` and `Hub.Refresh`. Those two calls are gone from the session
- Out of scope: `main`, the stale line
- Domain skills: none

### Task 1.7: Wire the store into the process and the queue row
**Status:** done — `5a67539`
- Files: Modify `cmd/printago-buddy/main.go`, `internal/web/live_hub_test.go`
- TDD: no
- UI flow: Flow 2
- Verify: `go test ./internal/web/ -count=1 -run TestLiveHubApplyPrintJob && go build -o /dev/null ./cmd/printago-buddy`
- Acceptance:
  - `main` constructs `printago.NewStore` around `printago.NewClient` and passes that store to the session, the scheduler, the filament tagger, and the web server
  - `OnChange` is `Hub.Refresh`
  - Applying a print-job UPDATE through the store and refreshing the hub sends an `upsert` for that job id
  - The upsert HTML still shows the pre-update filament label from the kept `partBuild` and the pre-update preview URL from the kept thumbnail URI
  - Production readers of `GetPrintJobs` are `BuildQueueView` and the smart-queue scheduler. Production readers of `GetPrinters` and `GetPrinterSlots` are those two plus the filament tagger. `GetMaterials` and `GetMaterialVariants` are read by `BuildQueueView` and the filament tagger. `GetPartMaterialAssignments` is read by `fetchAllPartAssignments`. They read the store once `main` is wired
- Out of scope: `#data-status`, deleting `CachingClient`
- Domain skills: none

## Batch 2: Background refresh
**Status:** done
**Scope:** In-place refresh, the stale clock, and removal of the old cache. Excludes: the HTML element and the socket frame.

### Task 2.1: Refresh merge
**Status:** done — `be9cf39`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 4
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreRefresh'`
- Acceptance:
  - A quiet successful print-job refresh replaces jobs and sets `restAt` and `partBuildAt`
  - A job id applied from MQTT during that fetch keeps the MQTT fields and copies `partBuild`, `buildThumbnailUri`, and `thumbnailUri` from the REST job
  - A failed refresh keeps the previous jobs and the previous timestamps
  - A part-assignment refresh that fails one part id keeps the previous assignment map and `restAt`
  - A successful assignment refresh replaces the map with the returned assignments
- Out of scope: The ticker, `DataStatusText`, the page
- Domain skills: none

### Task 2.2: Refresh loops and stale text
**Status:** done — `665c1e6`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`, `cmd/printago-buddy/main.go`
- TDD: yes
- UI flow: Flow 4
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreDataStatus|TestStoreRefreshLoop' && go build -o /dev/null ./cmd/printago-buddy`
- Acceptance:
  - `main` calls `store.Run` with the same context it passes to the scheduler
  - Production short interval is 1 minute and the long interval is 5 minutes. The status check is 1 second. Tests inject shorter values and a clock
  - `DataStatusText` is `""` until print jobs, printers, slots, materials, and variants have each succeeded
  - With those successes, text is `Data is stale` when printers, slots, or a started part-assignment clock is more than 1 minute old, materials or variants are more than 5 minutes old, or `partBuildAt` is more than 1 minute old. An age equal to the interval stays `""`
  - A failed refresh does not call `OnChange`. The status loop calls `OnChange` when the text changes
  - The loops do not refresh once before the first interval. The snapshot remains the first fill
- Out of scope: The HTML element
- Domain skills: none

### Task 2.3: Remove CachingClient
**Status:** done — `2e1512c`
- Files: Delete `internal/printago/caching_client.go`, `internal/printago/caching_client_test.go`. Modify any remaining production caller.
- TDD: no
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/realtime/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1`
- Acceptance:
  - `main` does not construct `CachingClient`
  - No production caller calls `Invalidate`
  - `go test` of the packages above passes
- Out of scope: `#data-status`
- Domain skills: none

## Batch 3: Stale line
**Status:** done
**Scope:** The status element, the socket frame, and `AGENTS.md`. Excludes: any further MQTT topic.

### Task 3.1: Script applies the data-status frame
**Status:** done — `969d51e`
- Files: Modify `internal/web/live_diff.go`, `internal/web/templates/live.js`, `internal/web/live_diff_test.go`, `internal/web/live_script_test.go`
- TDD: yes
- UI flow: Flow 1, Flow 4
- Verify: `go test ./internal/web/ -count=1 -run 'TestLiveMessageDataStatus|TestLiveScriptDataStatus'`
- Acceptance:
  - Marshaled `data-status` with empty text is `{"type":"data-status","text":""}`
  - Marshaled stale text is `{"type":"data-status","text":"Data is stale"}`
  - `liveApplyDataStatus("Data is stale")` sets `#data-status` to that text and leaves `#live-status`, `#half-life-input`, and `#queue-live` unchanged
  - `liveApplyDataStatus("")` clears `#data-status`
  - A `snapshot` frame does not change `#data-status`
- Out of scope: The hub sending the frame
- Domain skills: none

### Task 3.2: First paint of #data-status
**Status:** done — `effb7f5`
- Files: Modify `internal/web/templates/queue.html`, `internal/web/handlers.go`, `internal/web/server.go`, `cmd/printago-buddy/main.go`, `internal/web/queue_page_test.go`
- TDD: yes
- UI flow: Flow 1, Flow 4, Flow 5
- Verify: `go test ./internal/web/ -count=1 -run 'TestQueuePageDataStatus|TestQueuePageJobLoadError'`
- Acceptance:
  - `Server.SetDataStatus` supplies the text. A nil function renders an empty span. `main` sets it to `store.DataStatusText`
  - A fresh queue response contains `<span id="data-status"></span>` immediately after `#live-status`, outside `#queue-live`, and the span's text is empty
  - `#live-status` on that response is `Connecting…`
  - A store whose `DataStatusText` is `Data is stale` renders that text in the span, including when the body says `No pending print jobs.`
  - A print-job getter error still renders `Failed to load print jobs: ` plus the cause, no table, and an empty `#data-status`
- Out of scope: The socket frame from the hub
- Domain skills: none

### Task 3.3: Hub sends data-status
**Status:** done — `f0f1c47` (+ review fixes: `5a7431b`)
- Files: Modify `internal/web/live_hub.go`, `internal/web/live_hub_test.go`
- TDD: yes
- UI flow: Flow 4
- Verify: `go test ./internal/web/ -count=1 -run 'TestLiveHubDataStatus'`
- Acceptance:
  - The first frames on an accepted socket are the `snapshot`, then `{"type":"data-status","text":""}` or the stale text when that is current
  - A later text change sends one `data-status` frame and does not send `snapshot`, `upsert`, or `remove`
  - A row change and a text change in one refresh send the row frames and one `data-status` frame
  - `GET /live?page=printers` is still `400` with body `unknown page` (superseded by [printers-page](../printers-page/), which accepts that page)
- Out of scope: `AGENTS.md`
- Domain skills: none

### Task 3.4: Document the store in AGENTS.md
**Status:** done — `38cf14b`
- Files: Modify `AGENTS.md`, `docs/design/mqtt-store/testing-strategy.md`
- TDD: no
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/realtime/ ./internal/web/ -count=1`
- Acceptance:
  - `AGENTS.md` describes `printago.Store` as the reader for printers, slots, materials, variants, part assignments, and print jobs
  - It says entity MQTT messages update that store, a failed refresh keeps the last copy, and `/queue` shows `Data is stale` in `#data-status` when a clock is past its interval
  - It says the MQTT dial skips certificate verification until the `realtime.printago.io` certificate is renewed
  - The coverage boxes in `testing-strategy.md` are checked
- Out of scope: New behaviour
- Domain skills: none
