# Tasks

Domain skills: none. UI tests are `httptest` plus the existing queue-page WebSocket helper.

`user-flows.md` is canonical. Each task's Acceptance uses those flow names.

## Batch 1: Batch tag client
**Scope:** `PATCH /v1/print-jobs/tags` on the Printago client and every `ClientInterface` implementor. Excludes: scheduler policy, queue-page copy.
**Status:** done

### Task 1.1: SetPrintJobUserTags
**Status:** done — `c47a1e5`
- Files: Modify `internal/printago/client.go`, `internal/printago/client_test.go`, `internal/printago/store.go`, `internal/printago/store_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/web/queue_page_test.go`, `internal/web/live_view_test.go`, `internal/jobs/filament_tagger_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ ./internal/smartqueue/ ./internal/web/ ./internal/jobs/ -count=1 -run 'TestSetPrintJobUserTags|TestStoreSetPrintJobUserTags'`
- Acceptance:
  - `SetPrintJobUserTags` sends `PATCH /v1/print-jobs/tags` with `printJobIds` and `add: ["buddy-hold"]`, and omits `remove` and `tags`
  - A remove call sends `remove: ["buddy-hold"]` and omits `add` and `tags`
  - An empty id list, more than 500 ids, both sides set, or neither side set returns an error and performs no HTTP request
  - A `409` and a `400` unwrap to `*printago.APIError` with that `Status`. The error text still starts with `API error `
  - `Store.SetPrintJobUserTags` forwards to the inner client and does not change the stored job
  - `enableAPI`, `recordingClient`, `viewClient`, `snapshotClient`, and `mockClient` implement the method
- Out of scope: Chunking, backoff, and which jobs are selected

## Batch 2: Tag diff
**Scope:** Pure selection of add, remove, and pin writes. Excludes: HTTP and the scheduler loop.
**Status:** done

### Task 2.1: TagDiff
**Status:** done — `21f9412`
- Files: Create `internal/smartqueue/tagdiff.go`, `internal/smartqueue/tagdiff_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run TestTagDiff`
- Acceptance:
  - While off, a managed job whose tags differ from `ClearTags` is a remove when `printer.id` is already absent and `buddy-hold` is present, and a pin write of the cleared map when `printer.id` is present
  - While on, an unassigned managed job that only lacks `buddy-hold` is an add. An assigned job whose `printer.id` or `buddy-hold` differs is one pin write of the `Pin` map, and is not also in the add or remove lists
  - Add and remove lists are oldest `createdAt` first, split into batches of at most 500. Pin writes are oldest first
  - A merged-plate child and a job with an unreadable `createdAt` are omitted while on. While off, an unreadable `createdAt` is still cleared. A child is always omitted
  - `user.tags` that is not an `&=` list is omitted from every write list and returned as a skipped id with `ErrUserTags`
  - A job that already matches is omitted
- Out of scope: Calling Printago, publishing a plan, running the queue

## Batch 3: Scheduler
**Scope:** Desired switch, settings, and background tag reconcile. Excludes: confirm copy.
**Status:** done

### Task 3.1: Desired switch and reconcile
**Status:** done — `d77f43a` (+ review fixes: `5d67bb9`, `d4ed61a`, `617ff5b`, `5f9b4e6`)
- Files: Modify `internal/smartqueue/scheduler.go`, `internal/smartqueue/scheduler_test.go`, `AGENTS.md`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestEnable|TestDisable|TestPoll|TestStartup|TestReconcile'`
- Acceptance:
  - `Enable` saves `enabled` true and the merging snapshot, publishes the switch on, pauses matching and automatic plate merging, and returns without a tag write. `Disable` saves `enabled` false, publishes the switch off, restores matching and the saved merging value, and returns without a tag write
  - `State.Enabled` writers: `Enable`, `Disable`. `State.Enabled` readers: `Poll`, `Prioritize` (move-to-front only while false), `publishLoaded`, `publishRecomputed`, `retryApply`. `Plan.Enabled` readers: `plan.go` publish copy, `live_view.go` `smartOn` and `smartQueueOn`. A failed settings call does not write the opposite bool
  - `Poll` and the pass kicked after a saved toggle apply `TagDiff`. Pure `buddy-hold` changes use `SetPrintJobUserTags`. `printer.id` changes use `UpdatePrintJobTags` with the diff's map. The pass snapshots jobs once and does not rebuild the diff from the store mid-pass
  - While on, tags are written only after the pause settings call has succeeded, and `RunQueue` runs only when every managed job matches and an assigned printer is ready. The new plan is published only after that match. While off, the plan is published without waiting for tag clears, and clears run even when group matching fails
  - The scheduler mutex is not held during a Printago call. After the in-flight call returns, a switch saved during the call ends that pass. The next pass uses the new `enabled` value
  - Each settings, batch, pin, and queue-run call uses a 10s timeout derived from the caller context. `SIGINT` and `SIGTERM` still cancel that context and do not turn the switch off
- Out of scope: 429, 409, 400, and unparseable-tag handling (Task 3.2). Confirm text (Task 4.1)

### Task 3.2: Tag-write failures
**Status:** done — `db7c32c`
- Files: Modify `internal/smartqueue/scheduler.go`, `internal/smartqueue/scheduler_test.go`
- TDD: yes
- UI flow: Flow 2 error paths, Flow 3 pause-retry, Flow 4 restart
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestReconcileBackoff|TestReconcileConflict|TestReconcileBadRequest|TestReconcileUnparseable|TestSettingsRetry'`
- Acceptance:
  - A tag `429` stops the pass, sets `.error` to `Smart queue update failed: ` plus the cause, leaves the switch as saved, and waits 1s, then 2s, 4s, 8s, 16s, then 60s before the next tag write. A later success resets the wait to 1s. The next pass continues from current tags. `Config.Now` supplies the clock when set, so the test advances time without sleeping
  - A batch `409` writes nothing for that request. The pass retries the first `len/2` ids, then the remainder. A one-id `409` is skipped until the next pass and named in `.error`
  - A `400` on a batch or a pin stops the rest of the pass, changes nothing for that call, and sets `.error` to `Smart queue update failed: ` plus the cause. The next pass tries again
  - An unparseable `user.tags` is skipped, `.error` contains that job id, other jobs in the pass are still written, and while on the queue does not run and the new plan is not published
  - Startup with `enabled` true or false and `settingsPending` set retries the settings call for that choice before tag writes. A settings failure leaves the switch as saved and retries on the next poll
- Out of scope: Confirm copy, hourly request counting

## Batch 4: Queue page
**Scope:** Confirm text and the POST success rule. Excludes: new routes.
**Status:** done

### Task 4.1: Toggle copy and early success
**Status:** done — `bf0777a`
- Files: Modify `internal/web/templates/queue.html`, `internal/web/queue_page_test.go`, `internal/web/live_view_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 3
- Verify: `go test ./internal/web/ -count=1 -run 'TestSmartQueueToggle|TestSmartQueuePost|TestSmartQueueInline'`
- Acceptance:
  - `#smart-queue-toggle` confirm while on is `Turn off smart queue? Printago automatic matching turns back on now. Printer assignments and park tags clear in the background.`
  - Confirm while off is `Turn on smart queue? Printago stops automatic matching now. Buddy assigns jobs in the background, and a printer starts only after those assignments are saved.`
  - `POST /smart-queue` with `enabled=off` returns `303` to `/queue` when the state file saves and the settings call succeeds, including when a job still has `buddy-hold`. Inline `X-Buddy-Inline: 1` returns `204` and the socket shows `Smart queue: Off`
  - `enabled=maybe` returns `303` to `/queue?error=invalid%20smart%20queue%20value` and does not write the state file. A settings failure after the file is saved returns `Smart queue update failed: ` plus the cause and the button shows the new choice
- Out of scope: Tag batch selection, backoff

## Implementation review fixes
- cycle 1 — `7d5d429` — settings turn waits without a mutex across Printago; settings run before a group-matching failure
