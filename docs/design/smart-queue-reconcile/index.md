# Smart queue reconcile

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on poll timing and automated writes during outages throughout this design.

The smart queue switch is the desired state. Saving it and updating Printago matching return to the operator immediately. A background pass then makes job tags match that choice. `buddy-hold` is added or removed with `PATCH /v1/print-jobs/tags`. `printer.id` stays a per-job patch.

`user-flows.md` is the behaviour contract. If another file disagrees with it, this index and `user-flows.md` win.

This replaces the turn-on, turn-off, and tag-write rules in [smart-queue](../smart-queue/). Matching, lanes, prioritize, and the assignment column otherwise stay as that design describes.

## Implementation status
**Status:** complete
**Review fixes:** `7d5d429`

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees |
| [public-surface.md](public-surface.md) | `POST /smart-queue` and `PATCH /v1/print-jobs/tags` |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

Turning smart queue off patches every managed job before it saves `enabled: false`, inside the page's 10-second request. A long queue ends in `context deadline exceeded`, and the switch stays on.

## Decisions

1. **`enabled` is the desired switch.** It is saved before tag writes. A failed settings call does not flip it back.
2. **The click updates matching only.** Turn-on pauses automatic matching and automatic plate merging. Turn-off restores automatic matching and the saved merging value. Both are one settings call in the request.
3. **Tags are reconciled in the background.** The pass starts after the click returns, and again on every poll. It reads the in-memory jobs once and writes every difference.
4. **`buddy-hold` uses the batch route.** `add` or `remove` of `buddy-hold`, at most 500 ids per request. A job that also needs `printer.id` changed is only in the per-job patch, with the full desired tag map.
5. **No request-count quota.** A 429 stops that pass and backs off. There is no 480 cap and no one-call-per-poll cap.
6. **The on-plan is published only after tags match.** While off, the plan is published without waiting for clears. While on, `RunQueue` waits until every managed job matches and an assigned printer is ready.
7. **While on, tags wait for a successful pause.** While off, clears run even if restoring matching failed or group matching failed.

## Architecture

`Enable` and `Disable` save the state file, publish the switch, call settings, and signal the scheduler loop. They do not patch jobs. The loop's pass calls `TagDiff` and then Printago. The scheduler mutex covers the in-memory flags only. It is released before each Printago call. After a call returns, a newer saved switch ends the pass.

`TagDiff` uses `Park`, `Pin`, and `ClearTags`. Merged-plate children are omitted. While on, a job with an unreadable `createdAt` is omitted. A `user.tags` value that is not an `&=` list is skipped and named in the plan error.

`SetPrintJobUserTags` is the only caller of `PATCH /v1/print-jobs/tags`. Non-2xx unwraps to `*printago.APIError`.

## Assumptions

- Backoff after a tag 429 is 1s, 2s, 4s, 8s, 16s, then 60s, reset to 1s after a tag write succeeds. The scheduler reads time from `Config.Now` when that function is set, and from `time.Now` otherwise.
- A 409 list splits into the first `len/2` ids and the remainder, first half then second half. A list of one id is not split.
- A 409 splits that id list in half in the same pass. A one-id 409 waits for the next pass.
- A 400 stops the rest of that pass.
- Each settings, batch, pin, and queue-run call has a 10s deadline derived from the caller context.
- The state file gains no field. `settingsPending` stays in memory and starts true, for both switch directions.
- The batch never sends the `tags` replacement field.
- Other user tags are left to the batch endpoint's add/remove. A pin patch still sends the full `requiredPrinterTags` map from the pass snapshot, as `UpdatePrintJobTags` does today.
- Confirm copy is exactly the two sentences in `user-flows.md`.

## Non-goals

- No low-priority parking and no change to `processLowPriorityJobs`.
- No hourly request meter.
- No new queue-page status line for in-progress cleanup.
- No batch API for `printer.id`.
- Shutdown still does not turn smart queue off and does not drain leftover tag writes.

## Testing strategy

Go tests only. `TestTagDiff` covers Flow 2's selection rules. Scheduler tests cover Flows 1–4 except the confirm sentences. `TestSmartQueueToggle`, `TestSmartQueuePost`, and `TestSmartQueueInline` cover the button copy and the POST results in Flows 1 and 3.

## Production checks

1. **Graceful shutdown.** `SIGINT` and `SIGTERM` cancel the scheduler context, as `cmd/printago-buddy/main.go` does today. The poll stops accepting a new pass. The in-flight Printago call uses that context and a 10s deadline, so cancel unblocks it. Leftover tag writes are not drained. The switch is left as saved. The process then takes the existing cron-stop path. This change adds no second process and no new process-level deadline.
2. **Eventual consistency.** The switch is read-your-writes: the state file is saved and the switch is published before the HTTP response. Job tags can lag. While on, the assignment column stays on the last fully applied plan, so the operator does not see a pair that has not been written. While off, a job that still has `buddy-hold` or `printer.id` stays constrained. A repeated add or remove of `buddy-hold` is safe. A pin patch can rewrite other tag keys from the pass snapshot; that snapshot is taken once per pass and is not refreshed mid-pass.
3. **Caching.** N/A — this change adds no cache. The existing plan cache keeps the last published plan.
4. **Concurrency.** One pass runs at a time on the scheduler loop. The mutex covers in-memory flags only and is not held across a Printago call. A second toggle during a call waits for that call, then the next pass reads the new `enabled` value. Tag add/remove and pin patches are idempotent for the desired map of that pass.
5. **Dependency boundaries.** Callers use `ClientInterface`. `SetPrintJobUserTags` is on that interface. Tests use the existing doubles.

## Batches

1. **Batch tag client** — the Printago method and the test doubles.
2. **Tag diff** — which jobs to add, remove, or pin.
3. **Scheduler** — desired switch, settings, and the background pass, including failures.
4. **Queue page** — confirm copy and POST success before tags are done.

Task acceptance and verify commands are in [tasks.md](tasks.md).
