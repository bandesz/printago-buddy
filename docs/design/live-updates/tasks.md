# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. UI tests are `httptest`, a WebSocket client, and goja, as `testing-strategy.md` describes.

## Batch 1: Realtime refresh
**Status:** done
**Scope:** The MQTT session and the refetch signal. Excludes: HTML, the WebSocket, and `main` beyond starting the session.

### Task 1.1: Session config
**Status:** done — `687e541`
- Files: Create `internal/realtime/session.go`, `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -count=1 -run TestSessionConfig`
- Acceptance:
  - Username is the store id and password is the API key with no `ApiKey ` prefix
  - A 30-character key `abcdefghijklmnopqrstuvwxyz0123` produces a client id `apiclient_abcdefghijklmnopqrstuvwx_` plus 8 hex characters
  - Two `SessionConfig` values from the same process suffix match. A new suffix is not built on reconnect
  - A key shorter than 24 characters uses the whole key as the middle part
  - The dial URL is `mqtts://realtime.printago.io:8883`, or the library's translated scheme when `mqtts` is rejected, and the test asserts that translated string
  - The seven topic strings in `architecture.md` are the subscription list, at QoS 0, with clean session true
- Out of scope: Dialing a broker, `Invalidate`
- Domain skills: none

### Task 1.2: Classify messages and store printer stats
**Status:** done — `0051ade`
- Files: Modify `internal/realtime/session.go`, `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -count=1 -run 'TestClassifyMessage|TestPrinterStats'`
- Acceptance:
  - A printer-stats payload `{"printerId":"p1","state":"printing","isOnline":true,"receivedAt":"t1","expiresAt":"t2"}` stores that stat and does not request a refetch
  - A second payload for `p1` replaces the first. A payload for `p2` keeps `p1`
  - `PrinterStats` returns a copy
  - An empty payload, invalid JSON, or a printer-stats object without `printerId` returns a drop and does not request a refetch
  - Each of the six entity topics requests one refetch and does not change stored stats
  - `stores/{storeId}/entities/parts` requests no refetch
- Out of scope: The coalesce timer, MQTT dial
- Domain skills: none

### Task 1.3: Invalidate the read cache
**Status:** done — `8370e98`
- Files: Modify `internal/printago/caching_client.go`, `internal/printago/caching_client_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -count=1 -run TestCachingClientInvalidate`
- Acceptance:
  - After a cached `GetPrinters`, `Invalidate`, the next `GetPrinters` calls the inner client
  - The same is true for `GetPrinterSlots`, `GetMaterials`, `GetMaterialVariants`, and `GetPartMaterialAssignments`
  - `GetPrintJobs` still calls the inner client on every call
  - `Invalidate` is a method on `*CachingClient`. It is not added to `ClientInterface`
- Out of scope: The refetch loop
- Domain skills: none

### Task 1.4: Coalesced refetch
**Status:** done — `eee60b5`
- Files: Modify `internal/realtime/session.go`, `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -count=1 -run TestCoalescedRefetch`
- Acceptance:
  - Two entity signals inside the injected window call the refetch function once
  - That call runs `Invalidate` before the refetch function
  - A printer-stats message does not call the refetch function
  - Cancelling the context makes `Run` return that context's error
  - A dial error is retried until cancel and does not panic
  - Auto-reconnect is on. The connect-retry interval is 5 seconds. `OnConnect` subscribes to the seven topics again
  - When `Run` handles a message, an empty payload, invalid JSON, or a printer-stats object without `printerId` is logged and the previous stat stays. An ignored topic is not logged as a drop
- Out of scope: `cmd/printago-buddy`, HTML
- Domain skills: none

### Task 1.5: Start the session from the process
**Status:** done — `dae67f8`
- Files: Modify `cmd/printago-buddy/main.go`, `internal/realtime/session.go`
- TDD: no
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -count=1 -run TestCoalescedRefetch && go build -o /dev/null ./cmd/printago-buddy`
- Acceptance:
  - `main` starts `Session.Run` on the same process context the scheduler uses
  - SIGINT or SIGTERM cancels that context
  - A broker failure does not call `os.Exit`
- Out of scope: The WebSocket route
- Domain skills: none

## Batch 2: Live hub
**Status:** done
**Scope:** Fragment diff, the queue view, and `GET /live`. Excludes: the page script and inline post status codes.

### Task 2.1: Diff two queue views
**Status:** done — `4d365b9` (+ review fixes: `e356479`)
- Files: Create `internal/web/live_diff.go`, `internal/web/live_diff_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -count=1 -run TestDiffQueue`
- Acceptance:
  - A nil previous view returns one `snapshot`
  - A banner, `smartQueueOn`, divider, or emptiness change returns one `snapshot` and no `upsert` or `remove`
  - A new id in the middle returns one `upsert` whose `before` is the following id
  - A changed row html returns one `upsert` and no `remove`
  - A disappeared id returns one `remove`
  - Two new rows return upserts in reverse display order
  - An unchanged view returns no messages
- Out of scope: REST, the socket
- Domain skills: none

### Task 2.2: Build the queue view
**Status:** done — `a05afbb`
- Files: Create `internal/web/live_view.go`, `internal/web/live_view_test.go`, Modify `internal/web/templates/queue.html`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -count=1 -run TestBuildQueueView`
- Acceptance:
  - A successful read renders `<div id="queue-live">` containing `#smart-queue-toggle` and `<tr id="job-{id}">` for each visible pending job
  - Assignment text uses `assignmentLabel`. Filament chips use `JobFilaments`. The best-matching cell uses `RankJobPrinters` and is absent when the plan is enabled
  - `GetPrintJobs` error yields banner `Failed to load print jobs: ` plus the cause and no table
  - A part-assignment error logs a warning, leaves that job's filament list empty, and adds no banner
  - A non-empty `plan.Err` after a successful read is the banner, and the table is present when the read returned jobs
  - `GetPrinters` failure yields banner `Failed to load printers: ` plus the cause and no table when no previous view exists. `GetPrinterSlots`, `GetMaterials`, and `GetMaterialVariants` use `Failed to load printer slots: `, `Failed to load materials: `, and `Failed to load material variants: ` the same way
  - A job with `Priority == 1000` is in the low section. Any other priority is normal. The low-priority divider is present only when the low section is non-empty
- Out of scope: The HTTP upgrade
- Domain skills: none

### Task 2.3: Notify the hub when a plan is published
**Status:** done — `244e701`
- Files: Modify `internal/smartqueue/plan.go`, `internal/smartqueue/plan_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestPlanCachePublishNotifies|TestPlanCache'`
- Acceptance:
  - `Publish` stores the plan, releases the cache mutex, then calls the listener with a clone
  - The listener's mutation of that clone does not change `Snapshot`
  - `SetListener` installs the function `Publish` calls. A nil listener leaves `Publish` and `Snapshot` as they are
  - The listener is not invoked while the cache mutex is held
- Out of scope: Rendering HTML inside the listener
- Domain skills: none

### Task 2.4: Serve `GET /live`
**Status:** done — `d1a6ba7` (+ review fixes: `d6f7f28`)
- Files: Create `internal/web/live_hub.go`, `internal/web/live_hub_test.go`, Modify `internal/web/server.go`, `internal/smartqueue/scheduler.go`, `cmd/printago-buddy/main.go`
- TDD: yes
- UI flow: Flow 2, Flow 9, Flow 10
- Verify: `go test ./internal/web/ -count=1 -run 'TestLiveHub|TestLivePageQuery|TestLiveSocketSurvivesWriteTimeout'`
- Acceptance:
  - `GET /live?page=printers` returns `400` and body `unknown page` and does not upgrade (superseded by [printers-page](../printers-page/), which accepts that page)
  - `GET /live?page=queue` upgrades, and the first frame is a `snapshot` whose `html` contains `id="queue-live"`
  - The test changes the fake client's jobs and calls `Hub.Refresh`. A job added after connect produces an `upsert` or, when the table was empty, a `snapshot` that contains the new `#job-{id}`
  - When a view is already showing and `Refresh` then fails `GetPrintJobs`, the next frame is a `snapshot` whose banner is `Failed to load print jobs: ` plus the cause and whose rows are the previous rows
  - A job removed after connect produces a `remove`, or a `snapshot` with `No pending print jobs.` when it was the last row
  - A second socket receives that same `remove` or empty `snapshot`
  - `GetPrintJobs` failing on the first connect produces a `snapshot` with `Failed to load print jobs: ` and no `#job-`
  - A later successful rebuild produces a `snapshot` that contains the row and no `.error`
  - With `http.Server.WriteTimeout` set to 200ms, the socket still accepts a server frame after 500ms of silence
  - `GET /live?page=queue` that does not ask to upgrade returns `400` and does not upgrade. A text frame from the client is ignored and the socket stays open
  - When a view is already showing, a failed `GetPrinters`, `GetPrinterSlots`, `GetMaterials`, or `GetMaterialVariants` produces a `snapshot` whose banner is that call's existing failure sentence and whose rows are the previous rows
  - The hub sends a ping every 30 seconds. A test may inject a shorter interval
  - With smart queue off, a loaded-filament change that changes the best-matching cell produces one `upsert` (`TestLiveHubFilamentUpsert`)
  - A non-empty `plan.Err` produces one `snapshot` whose banner is that error and whose assignment cells stay on the published plan (`TestLiveHubPlanErrorSnapshot`)
  - `Scheduler.SetPlanListener` installs the listener on the unexported plan cache. `main` installs the hub listener and passes `Hub.Refresh` as the session refetch function before `scheduler.Run` and `Session.Run` start. The listener does a non-blocking send on a buffer of one and does not call `Poll`, `Enable`, `Disable`, or `Prioritize`
- Out of scope: The page script, inline `204` responses
- Domain skills: none

## Batch 3: Queue page
**Status:** done
**Scope:** The document the operator loads, the script, and the inline posts. Excludes: `/printers`.

### Task 3.1: Queue markup
**Status:** done — `6b7db66` (+ review fixes: `fc22b17`, `ea95e1d`)
- Files: Modify `internal/web/templates/queue.html`, `internal/web/handlers.go`, `internal/web/queue_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 10 step 1
- Verify: `go test ./internal/web/ -count=1 -run 'TestQueuePageGoesLive|TestQueuePageJobLoadError|TestQueuePageDoesNotMatchOnReload|TestEmptyQueuePage|TestQueueBanner'`
- Acceptance:
  - `GET /queue` returns `200` HTML with `#live-status` text `Connecting…`, `#queue-live`, and `#job-{id}` for a visible job
  - `#smart-queue-toggle` is inside `#queue-live`. `#half-life-input` is outside it
  - The response has no `#last-refresh` and the script source has no `location.reload`
  - `GET /queue?error=disk%20full` shows `disk full` in `.error` in that response
  - `#queue-live` on that response is the HTML `BuildQueueView` returns, plus the query text when `error` is set
  - `GetPrintJobs` failing on `GET /queue` returns `200` with `.error` text `Failed to load print jobs: ` plus the cause and no `#job-`
  - The smart-queue `onsubmit` still asks the Flow 5 and Flow 6 questions. Cancel `onsubmit` still asks `Cancel this job?`
  - Existing queue render tests still pass
- Out of scope: Applying a socket frame in the browser, `204` responses
- Domain skills: none

### Task 3.2: Inline queue posts
**Status:** done — `95ddfb5`
- Files: Modify `internal/web/handlers.go`, `internal/web/queue_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 3, Flow 4, Flow 5, Flow 6, Flow 7
- Verify: `go test ./internal/web/ -count=1 -run 'TestPrioritizeInline|TestPrioritizeInlineRejected|TestCancelInline|TestCancelInlineRejected|TestSmartQueueInline|TestHalfLifeInline|TestSmartQueuePost|TestPrioritizePost|TestQueueHalfLife'`
- Acceptance:
  - Writers are `handleSmartQueue`, `handlePrioritizeJob`, `handleCancelJob`, `handleHalfLife`, and `redirectQueue`. Invalid job ids on prioritize and cancel are writers too
  - Readers of the no-header path are `TestSmartQueuePost`, `TestPrioritizePost`, and `TestQueueHalfLife`: they still see `303` to `/queue` or `/queue?error=`
  - Reader of the header path is the page script, fed by these responses
  - `POST /prioritize-job` with `X-Buddy-Inline: 1` and a valid id returns `204` and an empty body. A second post for a job that is already marked does not call move-to-front
  - The same post with `id=nope` returns `422`, `Content-Type: text/plain; charset=utf-8`, and body `invalid job id`, and does not record a mark
  - A prioritize or move-to-front failure returns `422` with body `Failed to prioritize job: ` plus the cause
  - `POST /cancel-job` with the header and a valid id returns `204`, then `Hub.Refresh` runs, and an open socket receives a `remove` for that id or a `snapshot` of `No pending print jobs.` when it was the last row. A Printago error returns `422` with body `Failed to cancel job: ` plus the cause and does not call `Hub.Refresh`. `id=nope` returns `422` with body `invalid job id`
  - `POST /smart-queue` with the header and `enabled=on` returns `204`. `enabled=maybe` returns `422` with body `invalid smart queue value` and does not write the state file. A failed enable or disable returns `422` with body `Smart queue update failed: ` plus the cause
  - `POST /half-life` with the header and a valid value returns `204`. `halfLife=abc` returns `422` with body `Invalid half-life: abc`. A missing scheduler returns `422` with body `Failed to save half-life: smart queue is not running`
  - A body over 1024 bytes, or a body that fails to parse, is still `400` with body `bad request`. A non-POST is still `405` with body `method not allowed`
  - `TestSmartQueueInline` opens a socket. After `enabled=on` returns `204`, the next frame shows `Smart queue: On`, no best-matching column, and **Prioritize**. After `enabled=off` returns `204`, the next frame shows `Smart queue: Off`, the best-matching column, **Prioritize**, and the assignment column from the cached plan. The confirm questions stay on the form `onsubmit`
  - `TestPrioritizeInline`: after `204`, an open socket shows the job in the lane the existing prioritize rules produce. A second click returns `204` and the row stays
- Out of scope: The script that sends the header
- Domain skills: none

### Task 3.3: Page script
**Status:** done — `a952d74`
- Files: Create `internal/web/templates/live.js`, `internal/web/live_script_test.go`, Modify `internal/web/templates/queue.html`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 2, Flow 3, Flow 7, Flow 8
- Verify: `go test ./internal/web/ -count=1 -run 'TestLiveScript|TestQueuePageGoesLive'`
- Acceptance:
  - The socket URL is `ws://` or `wss://` plus the page host plus `/live?page=queue`, and `wss` is used when the page is `https`
  - `submit` on `document` sends `fetch` with `X-Buddy-Inline: 1`. A second submit on that form while the fetch is in flight does not send
  - `liveApplySnapshot` replaces `#queue-live` and leaves `#half-life-input` text unchanged
  - A half-life `204` sets `#half-life-input` to the trimmed submitted text. `halfLife` value ` 1h ` leaves the input as `1h`
  - `liveApplyUpsert` inserts `#job-{id}` before the `before` id, in the named section
  - `liveApplyRemove` removes `#job-{id}`
  - `liveSetActionError("invalid job id")` shows that text in `.error`. A later `upsert` leaves it. A `snapshot` that contains `.error` replaces it. A `snapshot` with no `.error` leaves it. `liveSetActionError("")` clears it
  - `liveStatus` is `Connecting…` before the first snapshot, `Live` after `liveApplySnapshot`, and `Reconnecting…` after a socket that had opened then closes
  - `liveScheduleDelay` is `1000`, `2000`, `4000`, then `15000`. `liveOnVisible` while the socket is closed connects without waiting for that delay
  - The script source has no `location.reload`
  - An initial `.error` from `?error=` is not an action error. A snapshot with no `.error` removes that text and does not copy it back. A snapshot that contains `.error` shows the server banner instead
- Out of scope: MQTT, `/printers`
- Domain skills: none

### Task 3.4: Document the live queue
**Status:** done — `f372a69`
- Files: Modify `README.md`, `AGENTS.md`
- TDD: no
- UI flow: N/A
- Verify: `go build -o /dev/null ./cmd/printago-buddy`
- Acceptance:
  - The README queue section describes `/queue` opening a WebSocket to `/live?page=queue`, updating rows in place, and `#live-status` showing `Connecting…`, `Live`, or `Reconnecting…`
  - The README no longer describes a 10-second refresh or a last-refreshed timestamp
  - `AGENTS.md` names `internal/realtime` and the route `GET /live`
- Out of scope: Code behaviour
- Domain skills: none
