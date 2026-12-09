# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. UI tests are `httptest`, a WebSocket client, and goja, as on the queue page.

Adding a `ClientInterface` method updates every implementation in that same task: `Store`, `*Client`, `snapshotClient` in `internal/printago/store_test.go`, `recordingClient` in `internal/web/queue_page_test.go`, `viewClient` in `internal/web/live_view_test.go`, `enableAPI` in `internal/smartqueue/scheduler_test.go`, `passClient` in `internal/smartqueue/scheduler_pass_test.go`, and `mockClient` in `internal/jobs/filament_tagger_test.go`.

## Batch 1: Store reads
**Status:** done
**Scope:** Fields and caches the page reads. Excludes: colour, next job, HTML.

### Task 1.1: Decode printer online, confirmed-ready, and current job id
**Status:** done — `74d29a6`
- Files: Modify `internal/printago/types.go`, `internal/printago/client_test.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run 'TestGetPrinters|TestStoreApplyPrinterReadyFields'`
- Acceptance:
  - `GetPrinters` decodes `isOnline`, `confirmedReady`, and `printingJobId`
  - A null `printingJobId` decodes as a nil pointer
  - A payload that omits the three fields yields `isOnline` false, `confirmedReady` false, and a nil `printingJobId`
  - Existing assertions on `id`, `name`, and `tags` still pass
  - An MQTT printer entity with those three fields is returned by `Store.GetPrinters`
  - An MQTT printer entity that omits them stores false, false, and nil
- Out of scope: Confirm-ready write, print-job fields, HTML

### Task 1.2: Confirm printer ready and hold the value
**Status:** done — `4f2a576`
- Files: Modify `internal/printago/client.go`, `internal/printago/store.go`, `internal/printago/client_test.go`, `internal/printago/store_test.go`, `internal/web/queue_page_test.go`, `internal/web/live_view_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/smartqueue/scheduler_pass_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: Flow 8 hold
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestConfirmPrinterReady|TestStoreConfirmPrinterReady'`
- Acceptance:
  - `ConfirmPrinterReady(ctx, id, true)` sends `PATCH /v1/printers/confirm-ready` with `{"ids":["<id>"],"ready":true}`
  - `ready` false sends `"ready":false`
  - A non-2xx response returns an error that includes the status code and does not change the stored printer
  - On success, a stored printer's `confirmedReady` becomes the posted bool
  - A following printer replace whose `confirmedReady` differs keeps the held bool
  - A following printer replace whose `confirmedReady` equals the hold clears the hold and keeps that bool
  - A printer id that is not stored still sends the PATCH and does not insert a row
- Out of scope: The `/printers/ready` route

### Task 1.3: Decode assigned printer, error message, and printing start
**Status:** done — `56d1ed4`
- Files: Modify `internal/printago/types.go`, `internal/printago/client_test.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run 'TestGetPrintJobs_|TestStoreApplyPrintJobStatusFields'`
- Acceptance:
  - `PrintJob` decodes `assignedPrinterId`, `errorMessage`, and `printingStartedAt`. Nulls decode as nil pointers
  - `GetPrintJobs` still requests `status=pending` only
  - A full MQTT entity that omits those three keys stores nil
  - A `changes` merge that sets `errorMessage` keeps `assignedPrinterId` and `printingStartedAt`
- Out of scope: The active-job map, telemetry

### Task 1.4: REST reads for one job and for active statuses
**Status:** done — `86b4802`
- Files: Modify `internal/printago/client.go`, `internal/printago/client_test.go`, `internal/printago/store.go`, `internal/printago/store_test.go`, `internal/web/queue_page_test.go`, `internal/web/live_view_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/smartqueue/scheduler_pass_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestGetPrintJob$|TestGetPrintJobsByStatus|TestClientGetActivePrintJobs|TestStoreGetActivePrintJobs'`
- Acceptance:
  - `GetPrintJob` sends `GET /v1/print-jobs/{id}?include=partBuild` and decodes one job, including `partBuild`
  - `GetPrintJobsByStatus(ctx, "printing")` sends `status=printing`, `hidden=false`, `limit=200`, `sort=queueOrder`, and `include=partBuild`, and follows `offset` the same way `GetPrintJobs` does
  - `Client.GetActivePrintJobs` calls that helper for `printing`, `paused`, and `sending-to-printer` only, and returns the concatenation
  - `GetPrintJobs` still requests `status=pending` only
  - `Store.GetActivePrintJobs` does not call the inner client on a read
- Out of scope: Filling the active map from refresh, telemetry

### Task 1.5: Keep active jobs out of the pending map
**Status:** done — `b8ef2b7`
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreActivePrintJobs|TestStoreGetPrintJobs|TestStoreApplyPrintJob'`
- Acceptance:
  - `GetPrintJobs` returns only the pending map. Writers stay the pending REST merge, MQTT apply into that map, and `CancelPrintJob`. Readers stay `Store.GetPrintJobs`, the scheduler's two `GetPrintJobs` calls, and `BuildQueueView`
  - A job stored only in the active map is absent from `GetPrintJobs`
  - A pending job remains in `GetPrintJobs` after an unrelated active-job upsert
  - MQTT status `printing` upserts the active map and still updates the pending map as it does today
  - MQTT status `pending` removes that id from the active map
  - A `changes` merge that does not mention `status` does not change active membership
  - DELETE removes the id from both maps
  - `CancelPrintJob` removes the id from both maps when the inner call returns nil
  - `Store.GetPrintJob` returns the active row, else the pending row, else the error `print job not found`, and does not call REST
- Out of scope: The refresh loop, `DataStatusText`, HTML

### Task 1.6: Refresh active jobs and count them toward stale
**Status:** done — `5e883e0` (+ review fixes: `74164a2`)
- Files: Modify `internal/printago/store.go`, `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 11
- Verify: `go test ./internal/printago/ -count=1 -run 'TestStoreRefreshActivePrintJobs|TestStoreDataStatus'`
- Acceptance:
  - The connect snapshot and the one-minute refresh fill the active map from `inner.GetActivePrintJobs`, then `inner.GetPrintJob` for each non-empty `printingJobId` missing from that result
  - A 404 from `GetPrintJob` omits that id and does not fail the refresh
  - Any other error keeps the previous active map and the previous active clock
  - An id touched by MQTT during the read keeps the stored active row. An id in neither the result nor the touched set is removed
  - The pending merge does not remove active rows
  - The part-assignment refresh requests part ids from the active map as well as the pending map. A failure keeps the previous assignment map
  - Before the first active success, `DataStatusText` ignores the active clock. Readers stay the queue `#data-status` text and the `data-status` frame, which still print the string unchanged
  - After that success, an active clock older than one minute makes `DataStatusText` return `Data is stale`
  - `GetPartMaterialAssignments` for an unknown part is still an empty slice and a nil error
- Out of scope: Telemetry, HTML

### Task 1.7: Cache the latest telemetry sample
**Status:** done — `0163bd8`
- Files: Modify `internal/printago/types.go`, `internal/printago/client.go`, `internal/printago/store.go`, `internal/printago/client_test.go`, `internal/printago/store_test.go`, `internal/web/queue_page_test.go`, `internal/web/live_view_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/smartqueue/scheduler_pass_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestGetPrintJobTelemetry|TestStoreTelemetryCache'`
- Acceptance:
  - `GetPrintJobTelemetry` on `*Client` sends `GET /v1/print-jobs/{id}/telemetry`
  - The sample with the greatest `t` supplies `Percent` and `TimeRemaining`. A null percent or time remaining is a nil pointer
  - No samples yields nil percent and nil time remaining
  - The event with the greatest `t` supplies `Severity`, `Message`, and `At`. No events yields a nil latest event
  - An earlier event with severity `error` is not selected when a later event exists
  - `Store.GetPrintJobTelemetry` returns the cache and does not call the inner client. A missing id returns the zero value and a nil error
  - After a successful active merge, the refresh calls the inner client for each active job in `printing`, `paused`, `sending-to-printer`, or `failed`
  - One id's error keeps that id's previous sample and still stores the other ids
  - An id that is no longer current is dropped from the cache
  - `DataStatusText` does not change because a telemetry sample is old
  - A successful refresh calls `OnChange` when a sample changes and the active rows do not
- Out of scope: Colour, overlay copy, the printers page

## Batch 2: Block decision
**Status:** done
**Scope:** Pure functions. Excludes: HTTP routes and templates.

### Task 2.1: Classify a printer and format progress
**Status:** done — `12745d4`
- Files: Create `internal/web/printers_status.go`, `internal/web/printers_status_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -count=1 -run 'TestClassify|TestFormatPercent|TestFormatTimeLeft|TestErrorOverlay'`
- Acceptance:
  - `isOnline` false classifies as `offline` when a current job and an error event are also present
  - A known current job with status `failed` classifies as `error`
  - A cached telemetry event with severity `error` classifies as `error` when the job status is `paused`
  - A latest event that is not severity `error` classifies a `paused` job as `running`
  - Statuses `printing` and `sending-to-printer` classify as `running`
  - An online printer with no current job and a next job classifies as `ready`
  - An online printer with no current job and no next job classifies as `unmatched`
  - `FormatPercent(42.5)` is `43%`, `FormatPercent(-1)` is `0%`, `FormatPercent(140)` is `100%`
  - `FormatTimeLeft` maps `4332` to `1h 12m`, `3600` to `1h 0m`, `90` to `1m`, `59` to `<1m`, `0` to `0m`, and `-5` to `0m`
  - `ErrorOverlay` returns the latest error event message when it is non-empty, otherwise the job `errorMessage`, otherwise `Error`
- Out of scope: Selecting the next job, HTML

### Task 2.2: Preview edges ignore build-plate tags
**Status:** done — `35e6796`
- Files: Modify `internal/smartqueue/edges.go`, `internal/smartqueue/edges_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestPreviewEdges|TestEdge'`
- Acceptance:
  - `Edges` results are unchanged: `TestEdgeTagsMatchOtherTagYieldsNoEdge` still yields no edge when `filament.type` is unmatched
  - `PreviewEdges` includes every edge `Edges` includes
  - A failing comparison whose key is `build_plate_textured` does not by itself refuse a preview edge
  - `user.tags` `&=build_plate_textured` does not refuse a preview edge when the printer tags omit `build_plate_textured`
  - `user.tags` `&=build_plate_textured|nozzle_0.4` refuses a preview edge when the printer tags omit `nozzle_0.4`
  - `user.tags` `&=build_plate_textured|nozzle_0.4` allows a preview edge when the printer tags contain `nozzle_0.4` and omit `build_plate_textured`
  - `user.tags` value `plain` still refuses a preview edge
  - `material-match` still refuses a preview edge
- Out of scope: Calling group matching, the printers page

### Task 2.3: Choose the current job and the next job
**Status:** done — `ae04efa`
- Files: Create `internal/web/printers_next.go`, `internal/web/printers_next_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -count=1 -run 'TestNextJobs|TestCurrentJob'`
- Acceptance:
  - A nil plan uses the smart-queue-off path
  - An enabled plan with a non-empty `Err` still assigns from its rows
  - With the plan enabled, an idle online printer receives the pending job in its `assigned` row
  - With the plan enabled, a printer with no `assigned` row receives no next job
  - With the plan enabled, two `assigned` rows for one printer keep the lower `queueOrder`
  - With the plan disabled, two idle printers that both have a preview edge to the earliest pending job both receive that job
  - With the plan disabled, a job whose only edge is `printer.id` for one printer is that printer's next job and not the other printer's
  - A later pending job fills a printer that has no preview edge to the earlier job
  - Jobs with `parentJobId` set are skipped
  - `CurrentJob` uses `printingJobId` when that id is in the active collection, including when that job's status is `failed`
  - When `printingJobId` is empty, `CurrentJob` picks `sending-to-printer` ahead of `printing`, then `paused`, from the active collection
  - A tie keeps the later `printingStartedAt`, then the greater id
  - A `failed` job is not current when `printingJobId` is empty
- Out of scope: HTTP, group-matching retries

## Batch 3: Printers page
**Status:** in progress
**Scope:** Nav, `/printers`, the ready post, the printers socket, and the HTML tests for every flow. Excludes: changing `Edges` or which jobs `GetPrintJobs` returns.

### Task 3.1: Nav, empty page, printer load failure, name order
**Status:** done — `f520a16`
- Files: Modify `internal/web/templates/base.html`, `internal/web/templates/queue.html`, `internal/web/server.go`, Create `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`, Modify `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 9 steps 1 and 2
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageOrdersByName|TestPrintersPageEmpty|TestPrintersPagePrinterLoadError|TestQueuePageNavListsPrintersFirst|TestQueuePageGoesLive'`
- Acceptance:
  - `GET /printers` returns `200` HTML with heading `Printers`, `#printers-live`, `#live-status` text `Connecting…`, and `#data-status` outside `#printers-live`
  - `body` has `data-live-page="printers"` and `data-live-root="printers-live"`
  - The response has no `#last-refresh` and the script source has no `location.reload`
  - `#nav-printers` is the first nav link, `href="/printers"`, label `Printers`, and class `active` on `/printers`
  - `GET /queue` renders `#nav-printers` before the Print Queue link, `#nav-printers` is not active, and `data-live-page` is `queue`
  - `GET /queue` still opens `/live?page=queue`
  - Printer `{id: b, name: alpha}` renders `id="printer-b"` before printer `{id: a, name: Beta}` renders `id="printer-a"`
  - Printers named `Same` with ids `b` and `a` render `id="printer-a"` before `id="printer-b"`
  - No printers renders `#printers-empty` with text `No printers.` and no `article.printer`
  - `GetPrinters` error renders `.error` text `Failed to load printers: ` plus the cause and no `article.printer`
  - `AGENTS.md` lists `GET /printers` on the printers page
- Out of scope: Thumbnails, progress, the ready post, socket frames
- Domain skills: none

### Task 3.2: Running block
**Status:** done — `3bf2a6b`
- Files: Modify `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 2, Flow 9 step 4
- Verify: `go test ./internal/web/ -count=1 -run TestPrintersPageRunningJob`
- Acceptance:
  - An online printer whose current job status is `printing` renders `data-status="running"`, class `status-running`, and the stylesheet background `#2563eb`
  - The block contains `img.job-thumbnail` whose `src` is `buildThumbnailUri` when that is set, otherwise `thumbnailUri`, and the filament chip from `JobFilaments`
  - A cached sample of percent `42.5` and `timeRemaining` `4332` renders `.progress` text `43%` and `.time-left` text `1h 12m`
  - A sample with a percent and a null `timeRemaining` renders `.progress` and no `.time-left`
  - A missing sample or a null percent renders no `.progress` and no `.time-left`, no telemetry banner, and the thumbnail stays
  - The test's client records no `GetPrintJobTelemetry` REST call during the page read. The handler reads the cached sample the fake already returned
  - An empty `PreviewURI` renders `.job-thumbnail-placeholder` and no `img.job-thumbnail`
  - `#ready-{id}` is disabled
  - Statuses `paused` (latest event not `error`) and `sending-to-printer` also render `data-status="running"`
- Out of scope: Ready, unmatched, offline, and error blocks
- Domain skills: none

### Task 3.3: Ready, unmatched, and offline blocks
**Status:** done — `3ea8980`
- Files: Modify `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 3, Flow 5, Flow 6
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageSmartQueueAssignment|TestPrintersPageUnmatched|TestPrintersPageOffline'`
- Acceptance:
  - With the plan enabled, an idle online printer assigned a pending job renders `data-status="ready"`, that job's thumbnail and filament chips, and background `#16a34a`
  - `#ready-{id}` is enabled and checked when `confirmedReady` is true, and enabled and unchecked when it is false, and `data-status` stays `ready`
  - An enabled plan with no assignment renders `data-status="unmatched"`, background `#ea580c`, the name, an enabled toggle, and no thumbnail or `.material-list`
  - `isOnline` false renders `data-status="offline"` and background `#94a3b8` even when `printingJobId` is set, with the name, an enabled toggle, and no thumbnail
  - This task does not call group matching when the plan is enabled
  - An enabled plan whose `Err` is non-empty renders that text in `.error` and still shows the assigned job
- Out of scope: Smart queue off, the error overlay, the ready post
- Domain skills: none

### Task 3.4: Shared next job while smart queue is off
**Status:** done — `db47660` (+ review fixes: `bfa18f5`)
- Files: Modify `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 4
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageSharedNextJobIgnoresBuildPlate|TestPrintersPageMatchKeySkipsSecondCall'`
- Acceptance:
  - With the plan disabled, two idle printers that can both run the earliest pending job both render `data-status="ready"` and that job's thumbnail
  - A `printer.id` pin renders that job only on the named printer
  - A partial filament match renders `data-status="unmatched"`
  - A failing tag whose key is `build_plate_textured` still renders `data-status="ready"`
  - `user.tags` `&=build_plate_textured|nozzle_0.4` renders `unmatched` on a printer whose tags omit `nozzle_0.4`
  - Group matching is called on the first of these requests. It is not called when every printer is offline or already has a current job
  - A second `BuildPrintersView` with the same pending ids, idle printer ids, tags, and slot material ids does not call group matching again
  - A truncated group-matching response is retried with the missing member ids, and the preview uses the combined groups
- Out of scope: Changing `Edges` or the plan, the ready post
- Domain skills: none

### Task 3.5: Error overlay
**Status:** done — `5f6eeca`
- Files: Modify `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 7
- Verify: `go test ./internal/web/ -count=1 -run TestPrintersPageErrorOverlay`
- Acceptance:
  - An online printer whose `printingJobId` job has status `failed` renders `data-status="error"`, background `#dc2626`, the job thumbnail and filaments, and `.error-overlay` with the job `errorMessage`
  - When `errorMessage` is empty and there is no error event, `.error-overlay` text is `Error`
  - A `paused` job whose latest cached event severity is `error` renders `data-status="error"` and the event message in `.error-overlay`
  - A `paused` job whose latest event severity is `info`, with an older `error` event, renders `data-status="running"` and no `.error-overlay`
  - `#ready-{id}` is enabled on the error block
- Out of scope: The ready post
- Domain skills: none

### Task 3.6: Ready toggle
**Status:** done — `9b5539c`
- Files: Modify `internal/web/server.go`, `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`, `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 8
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersReadyToggle|TestPrintersReadyToggleRejected'`
- Acceptance:
  - Activating an unchecked `#ready-{id}` posts `id` and `ready=on` to `/printers/ready` with `X-Buddy-Inline: 1`, responds `204`, and a following `BuildPrintersView` renders that checkbox checked
  - Activating a checked checkbox posts `ready=off`, responds `204`, and the checkbox renders unchecked with the same `data-status`
  - The URL is not redirected on those `204` responses
  - A running printer's `#ready-{id}` is `disabled` and has no `onchange`
  - Printago error with the inline header responds `422` with body `Failed to update printer ready: ` plus the cause. The checkbox stays unchecked when it was unchecked
  - `id=nope` with the inline header responds `422` with body `invalid printer id`
  - `ready=maybe` with the inline header responds `422` with body `invalid ready value`
  - Without the header, success is `303` to `/printers`, and `id=nope` is `303` to `/printers?error=invalid%20printer%20id`
  - `GET /printers/ready` responds `405` with body `method not allowed`
  - A successful post calls `Hub.Refresh` after the response is committed
  - `AGENTS.md` lists `PATCH /v1/printers/confirm-ready` with permission `printer.ready`
- Out of scope: Socket frame bytes (Task 3.8), load-failure banners
- Domain skills: none

### Task 3.7: Job, catalog, and match failures
**Status:** done — `7ec06c3`
- Files: Modify `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 9 steps 3 and 5, match row in `error-handling.md`
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageJobLoadError|TestPrintersPageCatalogLoadError|TestPrintersPageMatchError'`
- Acceptance:
  - A pending-job or active-job error, with printers already loaded and no previous view, renders `.error` text `Failed to load print jobs: ` plus the cause. An offline printer stays `offline`. A printer with `printingJobId` set renders `running` with no thumbnail, no filaments, and no `.progress`. Another online printer renders `unmatched` with no thumbnail
  - A slots, materials, or variants error renders the matching `Failed to load printer slots: `, `Failed to load materials: `, or `Failed to load material variants: ` banner and no `article.printer`. The view does not read the later getters
  - A group-matching error with smart queue off renders `Failed to match print jobs: ` plus the cause. The running printer stays `running` with its thumbnail. An idle online printer renders `unmatched`
  - A second view with the same match key does not call group matching again and keeps that banner
  - A second truncated group-matching page renders that same banner and the same blocks
  - When a previous view exists, a getter error keeps those articles and sets `.error` to the new line
- Out of scope: New Printago endpoints
- Domain skills: none

### Task 3.8: Printers socket
**Status:** done — `df20ae4` (+ review fixes: `d74f335`, `0517ab9`)
- Files: Modify `internal/web/live_hub.go`, `internal/web/live_hub_test.go`, `internal/web/server.go`, `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 1 step 5, Flow 10, Flow 12 step 2
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersLiveSnapshot|TestPrintersLiveUpsertAndRemove|TestPrintersLiveDataStatus|TestLivePageQuery|TestQueuePageGoesLive'`
- Acceptance:
  - `GET /live?page=printers` upgrades. The first frame is a `snapshot` whose `html` contains `id="printers-live"`. The next frame is `data-status`
  - A changed printer article is an `upsert` whose `html` contains `id="printer-{id}"` and whose `before` is the next printer id, or `""` when it is last
  - A deleted printer is a `remove` with that id
  - A banner change or the grid appearing or disappearing sends a `snapshot` and no `upsert`
  - A queue socket does not receive those printer `snapshot`, `upsert`, or `remove` frames
  - A printers socket does not receive a queue `upsert` for `#job-{id}`
  - `GET /live?page=other` returns `400` with body `unknown page` and does not upgrade
  - `GET /live?page=queue` still sends a queue snapshot
  - After a successful ready post, the refresh frame for the printers socket includes `#ready-{id}` checked. Flow 8 step 2 ships here; Task 3.6 ships the `204` and the view HTML
  - `AGENTS.md` says `/printers` reads the store and subscribes with `GET /live?page=printers`
- Out of scope: The browser script
- Domain skills: none

### Task 3.9: Script for the printers root
**Status:** done — `c3b5809` (+ review fixes: `1fdba42`)
- Files: Modify `internal/web/templates/live.js`, `internal/web/live_script_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 8 steps 1 and 6, Flow 12
- Verify: `go test ./internal/web/ -count=1 -run 'TestLiveScript|TestLiveScriptReconnect|TestPrintersLiveScript'`
- Acceptance:
  - With no `data-live-page`, `socketURL` is `/live?page=queue` and `liveApplySnapshot` replaces `#queue-live`
  - With `data-live-page="printers"` and `data-live-root="printers-live"`, `socketURL` is `/live?page=printers`
  - A printers `snapshot` replaces `#printers-live` and sets `#live-status` to `Live`
  - A printers `upsert` inserts `<article id="printer-{id}">` into `#printers` before the `before` id, and `""` appends it
  - A printers `remove` removes `#printer-{id}` and leaves other articles
  - A ready form `submit` sends `X-Buddy-Inline: 1`. A `204` clears `.error` and does not move the checkbox. A `422` shows the body in `.error` inside `#printers-live`
  - A snapshot with no `.error` puts a sticky action error back. A snapshot that contains `.error` clears the sticky error
  - `#data-status` updates from a `data-status` frame and the articles stay
  - Queue `TestLiveScript` and `TestLiveScriptReconnect` still pass
- Out of scope: Server routes
- Domain skills: none

### Task 3.10: Stale line on the printers page
**Status:** done — `5cdfeef`
- Files: Modify `internal/web/printers_page_test.go`, `internal/web/live_hub_test.go`, `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 11
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageDataStatusStale|TestPrintersLiveDataStatus|TestQueuePageDataStatusStale'`
- Acceptance:
  - `GET /printers` with `DataStatusText` `Data is stale` renders that text in `#data-status` and still renders the printer articles
  - An empty `DataStatusText` renders an empty `#data-status`
  - A `data-status` frame on a printers socket sets the text and does not send `snapshot`, `upsert`, or `remove`
  - `GET /queue` still renders `Data is stale` from the same function when the active-job clock is what made it stale
  - `AGENTS.md` says the stale line also counts active jobs after their first success, and that telemetry does not
- Out of scope: Changing the one-minute and five-minute intervals
- Domain skills: none
