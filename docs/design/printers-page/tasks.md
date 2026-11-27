# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. UI tests are `httptest` HTML assertions, as on the queue page.

Adding a `ClientInterface` method updates `CachingClient`, `stubClient` in `internal/printago/caching_client_test.go`, `recordingClient` in `internal/web/queue_page_test.go`, `enableAPI` in `internal/smartqueue/scheduler_test.go`, and `mockClient` in `internal/jobs/filament_tagger_test.go` in that same task.

## Batch 1: Printago reads
**Scope:** Decode the fields and add the calls the page needs. Excludes: colour, next job, HTML.

### Task 1.1: Decode printer online, confirmed-ready, and current job id
- Files: Modify `internal/printago/types.go`, `internal/printago/client_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run TestGetPrinters`
- Acceptance:
  - `GetPrinters` decodes `isOnline`, `confirmedReady`, and `printingJobId`
  - A null `printingJobId` decodes as a nil pointer
  - A payload that omits the three fields yields `isOnline` false, `confirmedReady` false, and a nil `printingJobId`
  - Existing assertions on `id`, `name`, and `tags` still pass
- Out of scope: Confirm-ready, print-job fields, HTML

### Task 1.2: Confirm printer ready
- Files: Modify `internal/printago/client.go`, `internal/printago/caching_client.go`, `internal/printago/client_test.go`, `internal/printago/caching_client_test.go`, `internal/web/queue_page_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestConfirmPrinterReady|TestCachingClientConfirmPrinterReady'`
- Acceptance:
  - `ConfirmPrinterReady(ctx, id, true)` sends `PATCH /v1/printers/confirm-ready` with `{"ids":["<id>"],"ready":true}`
  - `ready` false sends `"ready":false`
  - A non-2xx response returns an error that includes the status code
  - `CachingClient.ConfirmPrinterReady` calls the inner client on every call
- Out of scope: The `/printers/ready` route

### Task 1.3: Read one job and jobs by status
- Files: Modify `internal/printago/types.go`, `internal/printago/client.go`, `internal/printago/caching_client.go`, `internal/printago/client_test.go`, `internal/printago/caching_client_test.go`, `internal/web/queue_page_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestGetPrintJob|TestGetPrintJobsByStatus|TestGetPrintJobs_'`
- Acceptance:
  - `PrintJob` decodes `assignedPrinterId`, `errorMessage`, and `printingStartedAt`. Nulls decode as nil pointers
  - `GetPrintJob` sends `GET /v1/print-jobs/{id}?include=partBuild` and decodes one job, including `partBuild`
  - `GetPrintJobsByStatus(ctx, "printing")` sends `status=printing`, `hidden=false`, `limit=200`, `sort=queueOrder`, and `include=partBuild`, and follows `offset` the same way `GetPrintJobs` does
  - `GetPrintJobs` still requests `status=pending` only
  - `CachingClient` forwards both new methods on every call
- Out of scope: Choosing which job is current, telemetry

### Task 1.4: Read the latest telemetry sample and event
- Files: Modify `internal/printago/types.go`, `internal/printago/client.go`, `internal/printago/caching_client.go`, `internal/printago/client_test.go`, `internal/printago/caching_client_test.go`, `internal/web/queue_page_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/web/ ./internal/smartqueue/ ./internal/jobs/ -count=1 -run 'TestGetPrintJobTelemetry|TestCachingClientGetPrintJobTelemetry'`
- Acceptance:
  - `GetPrintJobTelemetry` sends `GET /v1/print-jobs/{id}/telemetry`
  - The sample with the greatest `t` supplies `Percent` and `TimeRemaining`. A null percent or time remaining is a nil pointer
  - No samples yields nil percent and nil time remaining
  - The event with the greatest `t` supplies `Severity`, `Message`, and `At`. No events yields a nil latest event
  - An earlier event with severity `error` is not selected when a later event exists
  - `CachingClient.GetPrintJobTelemetry` calls the inner client on every call
- Out of scope: Colour, overlay copy, the printers page

## Batch 2: Block decision
**Scope:** Pure functions. Excludes: HTTP routes and templates.

### Task 2.1: Classify a printer and format progress
- Files: Create `internal/web/printers_status.go`, `internal/web/printers_status_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -count=1 -run 'TestClassify|TestFormatPercent|TestFormatTimeLeft|TestErrorOverlay'`
- Acceptance:
  - `isOnline` false classifies as `offline` when a current job and an error event are also present
  - A known current job with status `failed` classifies as `error`
  - A latest telemetry event with severity `error` classifies as `error` when the job status is `paused`
  - A latest event that is not severity `error` classifies a `paused` job as `running`
  - Statuses `printing` and `sending-to-printer` classify as `running`
  - An online printer with no current job and a next job classifies as `ready`
  - An online printer with no current job and no next job classifies as `unmatched`
  - `FormatPercent(42.5)` is `43%`, `FormatPercent(-1)` is `0%`, `FormatPercent(140)` is `100%`
  - `FormatTimeLeft` maps `4332` to `1h 12m`, `3600` to `1h 0m`, `90` to `1m`, `59` to `<1m`, `0` to `0m`, and `-5` to `0m`
  - `ErrorOverlay` returns the latest error event message when it is non-empty, otherwise the job `errorMessage`, otherwise `Error`
- Out of scope: Selecting the next job, HTML

### Task 2.2: Preview edges ignore build-plate tags
- Files: Modify `internal/smartqueue/edges.go`, `internal/smartqueue/edges_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestPreviewEdges|TestEdge'`
- Acceptance:
  - `Edges` results are unchanged: `TestEdgeTagsMatchOtherTagYieldsNoEdge` still yields no edge when `filament.type` is unmatched
  - `PreviewEdges` includes every edge `Edges` includes
  - A failing comparison whose key is `build_plate_textured` does not by itself refuse a preview edge
  - `user.tags` `&=build_plate_textured` does not refuse a preview edge when the printer tags omit `build_plate_textured`
  - `user.tags` `&=build_plate_textured,nozzle_0.4` refuses a preview edge when the printer tags omit `nozzle_0.4`
  - `user.tags` `&=build_plate_textured,nozzle_0.4` allows a preview edge when the printer tags contain `nozzle_0.4` and omit `build_plate_textured`
  - `user.tags` value `plain` still refuses a preview edge
  - `material-match` still refuses a preview edge
- Out of scope: Calling group matching, the printers page

### Task 2.3: Choose the next job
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
  - `CurrentJob` uses `printingJobId` when it is set, including when that job's status is `failed`
  - When `printingJobId` is empty, `CurrentJob` picks `sending-to-printer` ahead of `printing`, then `paused`
  - A tie keeps the later `printingStartedAt`, then the greater id
  - A `failed` job is not current when `printingJobId` is empty
- Out of scope: HTTP, group-matching retries

## Batch 3: Printers page
**Scope:** Nav, `/printers`, the ready post, and the HTML tests for every flow. Excludes: MQTT, queue assignment changes.

### Task 3.1: Nav, empty page, printer load failure, name order
- Files: Modify `internal/web/templates/base.html`, `internal/web/server.go`, Create `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`, Modify `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 9 steps 1 and 2
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageOrdersByNameAndReloads|TestPrintersPageEmpty|TestPrintersPagePrinterLoadError|TestQueuePageNavListsPrintersFirst'`
- Acceptance:
  - `GET /printers` returns `200` HTML with heading `Printers`, `#printers`, `#last-refresh` text starting `Last refreshed: `, and a script that reloads after `10000` milliseconds
  - `#nav-printers` is the first nav link, `href="/printers"`, label `Printers`, and class `active` on `/printers`
  - `GET /queue` renders `#nav-printers` before the Print Queue link, and `#nav-printers` is not active
  - Printer `{id: b, name: alpha}` renders `id="printer-b"` before printer `{id: a, name: Beta}` renders `id="printer-a"`
  - Printers named `Same` with ids `b` and `a` render `id="printer-a"` before `id="printer-b"`
  - No printers renders `#printers-empty` with text `No printers.` and no `article.printer`
  - `GetPrinters` error renders `.error` text `Failed to load printers: ` plus the cause and no `article.printer`
  - `AGENTS.md` lists `GET /printers` on the printers page
- Out of scope: Thumbnails, progress, the ready post
- Domain skills: none

### Task 3.2: Running block
- Files: Modify `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 2
- Verify: `go test ./internal/web/ -count=1 -run TestPrintersPageRunningJob`
- Acceptance:
  - An online printer whose current job status is `printing` renders `data-status="running"`, class `status-running`, and the stylesheet background `#2563eb`
  - The block contains `img.job-thumbnail` whose `src` is `buildThumbnailUri` when that is set, otherwise `thumbnailUri`, and the filament chip from `JobFilaments`
  - A telemetry sample of percent `42.5` and `timeRemaining` `4332` renders `.progress` text `43%` and `.time-left` text `1h 12m`
  - A sample with a percent and a null `timeRemaining` renders `.progress` and no `.time-left`
  - A sample with a null percent renders no `.progress` and no `.time-left`, and the thumbnail stays
  - An empty `PreviewURI` renders `.job-thumbnail-placeholder` and no `img.job-thumbnail`
  - `#ready-{id}` is disabled
  - Statuses `paused` (latest event not `error`) and `sending-to-printer` also render `data-status="running"`
- Out of scope: Ready, unmatched, offline, and error blocks
- Domain skills: none

### Task 3.3: Ready, unmatched, and offline blocks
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
- Out of scope: Smart queue off, the error overlay, the ready post
- Domain skills: none

### Task 3.4: Shared next job while smart queue is off
- Files: Modify `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 4
- Verify: `go test ./internal/web/ -count=1 -run TestPrintersPageSharedNextJobIgnoresBuildPlate`
- Acceptance:
  - With the plan disabled, two idle printers that can both run the earliest pending job both render `data-status="ready"` and that job's thumbnail
  - A `printer.id` pin renders that job only on the named printer
  - A partial filament match renders `data-status="unmatched"`
  - A failing tag whose key is `build_plate_textured` still renders `data-status="ready"`
  - `user.tags` `&=build_plate_textured,nozzle_0.4` renders `unmatched` on a printer whose tags omit `nozzle_0.4`
  - Group matching is called on this request. It is not called when every printer is offline or already has a current job
  - A truncated group-matching response is retried with the missing member ids, and the preview uses the combined groups
- Out of scope: Changing `Edges` or the plan, the ready post
- Domain skills: none

### Task 3.5: Error overlay
- Files: Modify `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 7
- Verify: `go test ./internal/web/ -count=1 -run TestPrintersPageErrorOverlay`
- Acceptance:
  - An online printer whose `printingJobId` job has status `failed` renders `data-status="error"`, background `#dc2626`, the job thumbnail and filaments, and `.error-overlay` with the job `errorMessage`
  - When `errorMessage` is empty and there is no error event, `.error-overlay` text is `Error`
  - A `paused` job whose latest event severity is `error` renders `data-status="error"` and the event message in `.error-overlay`
  - A `paused` job whose latest event severity is `info`, with an older `error` event, renders `data-status="running"` and no `.error-overlay`
  - `#ready-{id}` is enabled on the error block
- Out of scope: The ready post, telemetry HTTP failure (Task 3.7)
- Domain skills: none

### Task 3.6: Ready toggle
- Files: Modify `internal/web/server.go`, `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, `internal/web/printers_page_test.go`, `AGENTS.md`
- TDD: no (UI flow test)
- UI flow: Flow 8
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersReadyToggle|TestPrintersReadyToggleRejected'`
- Acceptance:
  - Activating an unchecked `#ready-{id}` posts `id` and `ready=on` to `/printers/ready`, responds `303` to `/printers`, and the following page renders that checkbox checked
  - Activating a checked checkbox posts `ready=off`, responds `303` to `/printers`, and the checkbox renders unchecked with the same `data-status`
  - A running printer's `#ready-{id}` is `disabled` and has no `onchange`
  - Printago error responds `303` to `/printers?error=` with `Failed to update printer ready: ` plus the cause, and `.error` shows that text. The checkbox stays unchecked when it was unchecked
  - `id=nope` responds `303` to `/printers?error=invalid%20printer%20id` and `.error` shows `invalid printer id`
  - `ready=maybe` responds `303` to `/printers?error=invalid%20ready%20value` and `.error` shows `invalid ready value`
  - `GET /printers/ready` responds `405` with body `method not allowed`
  - `AGENTS.md` lists `PATCH /v1/printers/confirm-ready` with permission `printer.ready`
- Out of scope: Load-failure banners
- Domain skills: none

### Task 3.7: Job, catalog, match, and telemetry failures
- Files: Modify `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 9 steps 3 and 4, catalog and match rows in `error-handling.md`
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrintersPageJobLoadError|TestPrintersPageTelemetryError|TestPrintersPageCatalogLoadError|TestPrintersPageMatchError'`
- Acceptance:
  - A pending-job or active-job error renders `.error` text `Failed to load print jobs: ` plus the cause. An offline printer stays `offline`. A printer with `printingJobId` set renders `running` with no thumbnail, no filaments, and no `.progress`. Another online printer renders `unmatched` with no thumbnail
  - A telemetry error renders `Failed to load print progress: ` plus the cause. That running printer keeps its thumbnail and filaments and omits `.progress`. A second printer's progress still renders
  - A telemetry error on a `failed` job keeps `data-status="error"` and the overlay text from the job `errorMessage`
  - A slots, materials, or variants error renders the matching `Failed to load printer slots: `, `Failed to load materials: `, or `Failed to load material variants: ` banner and no `article.printer`
  - A group-matching error with smart queue off renders `Failed to match print jobs: ` plus the cause. The running printer stays `running` with its thumbnail. An idle online printer renders `unmatched`
  - A second truncated group-matching page renders that same banner and the same blocks
- Out of scope: New Printago endpoints
- Domain skills: none
