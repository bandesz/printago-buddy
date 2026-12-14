# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. UI tests are `httptest` and the existing page fixtures.

## Batch 1: Stale line

**Status:** done

**Scope:** `#data-status` follows the broker. Excludes: which collections `Run` refreshes, and telemetry.

### Task 1.1: Data is stale after the broker has been down for a minute

**Status:** done — `a690fbe`

- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`, `internal/web/queue_page_test.go`, `internal/web/printers_page_test.go`, `internal/web/live_hub_test.go`, `AGENTS.md`
- TDD: yes
- UI flow: Flow 4, Flow 5 step 1
- Verify: `go test ./internal/printago/ ./internal/web/ -count=1 -run 'TestStoreDataStatus|TestQueuePageDataStatus|TestPrintersPageDataStatusStale|TestStoreRefreshLoopStatusAnnounces|TestPrintersLiveDataStatus|TestLiveHubDataStatus'`
- Acceptance:
  - `DataStatusText` is `""` until print jobs, printers, slots, materials, and variants have each succeeded
  - After those five have succeeded, and apply is unpaused, `DataStatusText` is `""` when `restAt`, `mqttAt`, `partBuildAt`, and the active-job clock are each older than their previous interval
  - `ConnectionLost` records the drop from the store clock (`SetNow`). A second `ConnectionLost` moves that drop to the later `SetNow` time. `DataStatusText` stays `""` until the store clock is more than one minute past the later drop
  - One minute after a drop, while apply is still paused, `DataStatusText` is `""`. More than one minute after that drop, it is `Data is stale`
  - `Connected` clearing the pause after a snapshot commit makes `DataStatusText` `""` again, including when one collection read failed and the previous rows for that collection stay
  - A `Connected` call that returns without unpausing leaves the drop time in place
  - While `Connected` has paused for the snapshot and has not yet unpaused, a drop older than one minute still yields `Data is stale`
  - The pause `NewStore` starts with, and the pause `Connected` takes at entry, do not record a drop time. With no `ConnectionLost`, `DataStatusText` stays `""` after the five collections succeed and the clock jumps
  - Before the five collections have succeeded, `DataStatusText` is `""` even when `ConnectionLost` is more than one minute old
  - `RefreshPrintJobs`, `RefreshPrinters`, `RefreshPrinterSlots`, `RefreshMaterials`, `RefreshMaterialVariants`, `RefreshPartAssignments`, `RefreshActivePrintJobs`, an MQTT apply, and a `partBuildAt` update do not change the text while apply is unpaused
  - The one-second status loop still calls `OnChange` when the text changes and does not call it when the text stays the same
  - `GET /queue` renders `Data is stale` in `#data-status` from that down state and still shows the last rows, including an empty queue
  - `GET /printers` renders `Data is stale` in `#data-status` from that down state and still shows the last printer block
  - `GET /live?page=queue` and `GET /live?page=printers` copy `DataStatusText` into the opening `data-status` frame (`live_hub.go` `openClient`) and into a later `data-status` frame when a refresh sees a new text (`live_hub.go` `Refresh`). After the five collections have succeeded, an active-job clock older than one minute leaves that frame `""`. More than one minute after `ConnectionLost`, while apply is still paused, the frame text is `Data is stale`
  - `AGENTS.md` says `#data-status` is `Data is stale` when the broker has been down for more than one minute after a snapshot, and that collection clocks and telemetry age do not change it
- Out of scope: Removing refresh calls from `Run`, skipping telemetry, `Classify`

## Batch 2: Pending-job loop

**Status:** done

**Scope:** `Store.Run` reads pending print jobs only. Excludes: the stale text, telemetry fetches inside `Connected` and `RefreshActivePrintJobs`.

### Task 2.1: Run refreshes pending print jobs

**Status:** done — `272c2f6`

- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`, `AGENTS.md`
- TDD: yes
- UI flow: Flow 1 step 2, Flow 2
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreRefreshLoop'`
- Acceptance:
  - After the short interval, `Run` calls the pending print-job read and does not call `GetPrinters`, `GetPrinterSlots`, `GetMaterials`, `GetMaterialVariants`, `GetPartMaterialAssignments`, `GetActivePrintJobs`, `GetPrintJob`, or `GetPrintJobTelemetry`
  - `Run` does not start a long-interval refresh
  - The status loop still runs
  - `Run` waits one short interval before the first pending read
  - The pending read uses a 10 second timeout derived from the `Run` context. Cancel of that context returns from `Run` and from an in-flight read
  - A successful pending read updates jobs and `partBuildAt` and calls `OnChange`
  - A failed pending read keeps the previous jobs and `partBuildAt` and does not call `OnChange`
  - A direct `RefreshPrinters`, `RefreshPrinterSlots`, `RefreshMaterials`, `RefreshMaterialVariants`, `RefreshPartAssignments`, or `RefreshActivePrintJobs` still performs that read
  - `AGENTS.md` says the background refresh is the pending print-job read, and that printers, slots, materials, variants, part assignments, and active jobs load on connect and from MQTT
- Out of scope: `DataStatusText`, removing telemetry from `Connected` or `RefreshActivePrintJobs`

## Batch 3: Telemetry

**Status:** done

**Scope:** Telemetry no longer colours a block or fills the progress bar, and the store stops fetching it. Excludes: group matching and the pending-job loop.

### Task 3.1: Progress from printer-stats and errors from the job

**Status:** done — `22182aa`

- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`, `internal/web/printers_status.go`, `internal/web/printers_status_test.go`, `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`, `AGENTS.md`
- TDD: yes
- UI flow: Flow 3, Flow 5 step 2
- Verify: `go test ./internal/printago/ ./internal/web/ -count=1 -run 'TestStoreTelemetry|TestStoreRefreshActivePrintJobs|TestStoreConnected|TestClassify|TestErrorOverlay|TestPrintersPageRunningJob|TestPrintersPageErrorOverlay|TestPrintersPageLocalPrint|TestPrintersPageBadge|TestPrintersPagePanel|TestPrintersPageJobControls|TestPrintersPagePrinterControls'`
- Acceptance:
  - `Connected` reads active jobs and does not call `GetPrintJobTelemetry`
  - `RefreshActivePrintJobs` replaces active rows and does not call `GetPrintJobTelemetry`
  - `Classify(online, current, next)` returns `offline` when `online` is false, `error` when `current.Status` is `failed`, `running` for `printing`, `paused`, and `sending-to-printer`, `ready` when `next` is set, and `unmatched` otherwise. It has no event parameter
  - A paused job whose cached telemetry event would have been severity `error` classifies as `running`
  - `ErrorOverlay(job)` returns `errorMessage` when that string is non-empty, otherwise `Error`. It has no event parameter. A non-empty telemetry event message is not the overlay
  - `runningProgress(stat)` returns the formatted printer-stat percent and the time left from that stat's minutes. A nil percent returns `"", ""` even when a telemetry sample has a percent
  - `printerCard` is the only caller of `Classify`, `ErrorOverlay`, and `runningProgress`. It does not call `GetPrintJobTelemetry`. `BadgeText` still maps status `running` and job status `paused` to `Paused`
  - `BuildPrintersView` is the only HTML writer for `GET /printers` and for the printers live snapshot (`live_hub.go` calls `BuildPrintersView`). It calls `printerCard`
  - `GET /printers` for an online printer whose current job is `paused`, with a cached error event `nozzle clog`, renders `data-status="running"`, no `.error-overlay`, no `#panel-job-error`, and the status badge `Paused` on the card and in the panel. `#resume-print` is enabled and `#pause-print` is disabled. The telemetry message is not shown. The panel `.progress` and `.time-left` follow `runningProgress`
  - `GET /printers` for a `failed` job renders `data-status="error"` and `.error-overlay` with `errorMessage`, or `Error` when `errorMessage` is empty
  - `GET /printers` shows `.progress` from printer-stats when that stat's percent is set for the current job, and omits `.progress` and `.time-left` when that percent is nil
  - `*Client.GetPrintJobTelemetry` still sends `GET /v1/print-jobs/{id}/telemetry`
  - `AGENTS.md` says printers-page progress comes from printer-stats, a failed-job overlay comes from `errorMessage`, and the store does not poll telemetry
- Out of scope: Group matching, the shape of the `data-status` frame, deleting `GetPrintJobTelemetry` from the client
