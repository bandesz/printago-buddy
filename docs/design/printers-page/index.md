# Printers page

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on refresh intervals, stale-data warnings and assignment presentation throughout this design.

A printers floor page at `/printers`, first in the left nav. Each printer is a fixed block. The block colour is the printer's status. A running printer shows the current job. An idle printer with a next job shows that job.

The page reads [mqtt-store](../mqtt-store/) and pushes block fragments on the live socket from [live-updates](../live-updates/). It does not fetch those collections again while rendering, and it does not reload the document.

`user-flows.md` is the behaviour contract. If another file disagrees with it, this index and `user-flows.md` win, then the other file is updated to match.

This design supersedes the live-updates and mqtt-store rule that `GET /live?page=printers` is `400`. Queue frames, queue posts, and `#data-status` on `/queue` stay as those designs specify them.

## Implementation status
**Status:** complete
**Review fixes:** `e73eb85`

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees, in order |
| [public-surface.md](public-surface.md) | `GET /printers`, `GET /live?page=printers`, `POST /printers/ready` |
| [architecture.md](architecture.md) | Store reads, active jobs, telemetry cache, hub, ready hold |
| [error-handling.md](error-handling.md) | First-load banners, match failure, a rejected ready post |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

The queue page lists jobs. It does not show, at a glance, which printer is offline, printing, failed, or waiting on a next job. The operator has to open Printago for that floor view.

The queue page already keeps printers, slots, materials, variants, pending jobs, and part assignments in `printago.Store`, updates them from MQTT, and pushes HTML on `GET /live?page=queue`. The printers page has to use that path. A second per-request REST fetch would fight the store, and a timer reload is the behaviour live updates removed.

## Decisions

1. **Read the store.** `GET /printers` and the printers live view call the store getters. They do not call REST for printers, slots, materials, variants, pending jobs, active jobs, part assignments, or telemetry. Group matching and confirm-ready stay direct REST, which is how the store already treats matching and other writes.
2. **The same socket.** `GET /live?page=printers` is accepted. The hub keeps a printers view next to the queue view. `OnChange` and a plan publish rebuild both. A queue socket never receives a printer frame, and a printers socket never receives a queue row frame. Both receive `data-status`.
3. **Colour order.** Offline, then error, then running, then a next job, then no job. The ready toggle does not change the colour. It is disabled only while the block is running.
4. **Progress comes from printer-stats.** A running block uses `data.print.percent` and `data.print.timeRemaining` when that stat's `printJobId` is the current job. Percent is already 0–100. `timeRemaining` is minutes. The telemetry cache is the fallback when that stat has no percent. The page does not fetch telemetry while rendering.
5. **Next job.** With smart queue on, the block shows that printer's plan assignment. With smart queue off, it shows the earliest pending job the smart queue would allow on that printer, and the same job can show on every idle printer that can run it. A tag whose name starts with `build_plate_` does not block this preview. The smart queue plan and `Edges` stay unchanged. Group matching runs only when its match key changes.
6. **The corner toggle is Printago confirmed-ready.** The script posts with `X-Buddy-Inline: 1`, like the queue forms. The store sets `confirmedReady` on success and holds that value until a later printer payload echoes it. `/` still redirects to `/queue`.
7. **Pending jobs stay pending.** `GetPrintJobs` remains the pending collection. Current jobs live in a separate active collection so a printing job is not returned to the queue, the scheduler, or the filament tagger.

## Assumptions

- Block size is 240×320 pixels, gap 16 pixels, wrapping left to right. The card is white. The status colour is a 6px bar across the top (`offline` `#94a3b8`, `running` `#2563eb`, `ready` `#16a34a`, `unmatched` `#ea580c`, `error` `#dc2626`). The name is dark. The thumbnail sits on a `#f8fafc` inset.
- Names sort A–Z ignoring case, then by printer id.
- Percent rounds with `math.Round` and clamps to 0–100. `42.5` renders `43%`. `-1` renders `0%`. `140` renders `100%`.
- Time left drops leftover seconds. `0` and any negative value render `0m`. `1`–`59` render `<1m`. `90` renders `1m`. `3600` renders `1h 0m`. `4332` renders `1h 12m`.
- A printer with `enabled` false is still listed and uses the same colour rules.
- `isOnline` false is offline even when `printingJobId` is set.
- The current job is `printingJobId` when that id is non-empty and that job is in the active collection. Otherwise it is the active job whose `assignedPrinterId` is this printer, taking the first status in `sending-to-printer`, `printing`, then `paused`. Tied jobs use the later `printingStartedAt`, then the greater id. A `failed` job is current only when `printingJobId` points at it.
- Historical failed jobs are not listed. The active refresh does not request `status=failed`.
- `GET /v1/print-jobs/{id}/telemetry` exists even though `docs/printago-api-swagger.json` has no such path. The saved spec is not edited.
- A missing telemetry sample hides `.progress` and `.time-left`. A percent with a null `timeRemaining` shows the bar and hides `.time-left`. There is no telemetry banner.
- The latest telemetry event is the event with the greatest `t`. An older error event does not make the block red when a later event is not an error.
- Overlay text is that latest error event's message when it is non-empty, otherwise `errorMessage` on the job, otherwise `Error`.
- The operator does not act on the percent. Telemetry age does not make `#data-status` say `Data is stale`. Progress can lag up to one minute.
- After the first successful active-job refresh, that clock uses the one-minute stale interval and can make `#data-status` say `Data is stale` on `/queue` and on `/printers`. Before that first success, `DataStatusText` ignores the active-job clock.
- A printer MQTT or REST object that omits `isOnline`, `confirmedReady`, or `printingJobId` stores false, false, and nil. There is no absent-key keep for those fields.
- A full print-job entity that omits `assignedPrinterId`, `errorMessage`, or `printingStartedAt` stores nil. A `changes` merge still keeps fields it does not mention.
- A nil plan snapshot is smart queue off. A plan with `Enabled` true still supplies next jobs when `Err` is non-empty.
- `user.tags` that is not an `&=` list is not treated as a build-plate exception.
- The daemon still has no login.
- A `?error=` query is shown on the first response only. The first printers snapshot replaces it the way the queue snapshot replaces a query error.
- The match key is the sorted ids of pending jobs with no `parentJobId`, the sorted ids of online printers with no current job, and for each of those printers its sorted tags plus each slot's material id and variant id (empty when nil), slots ordered by slot id. An unchanged key does not call group matching again.
- `readyHold` clears only when a later printer replace carries the same `confirmedReady` value. Until then the held value is what the page shows.

## Non-goals

- No browser MQTT client and no slicer-progress topic. Printer-stats are not rendered.
- No per-request REST read of a collection the store already keeps.
- No change to which jobs `GetPrintJobs` returns.
- No change to smart queue assignment, reservations, or `Edges`.
- No printer detail page. The block is not a link.
- No cancel, prioritize, or filament editor on this page.
- No display of loaded spools except through the job's filament chips.
- No natural numeric sort (`Printer 2` before `Printer 10` is not required).
- The saved OpenAPI file is not edited by hand.
- `/` does not start opening `/printers`.
- Telemetry is not a sixth gating collection for the empty `#data-status` rule.

## Batches

1. **Store reads** — printer status fields, confirm-ready hold, job fields, active-job collection, telemetry cache.
2. **Block decision** — colour, progress text, preview edges, next job.
3. **Printers page** — nav, blocks, ready toggle, load failures, `page=printers` frames, script.

## Production checks

### 1. Graceful shutdown

N/A — this design adds no process. Active-job and telemetry refresh run inside `Store.Run`, which already stops when the process context is cancelled. Confirm-ready and group matching use a 10 second timeout on the request context, the same bound as the queue posts. `Hub.Refresh` after a ready post uses a 10 second background context, the same bound as cancel.

### 2. Eventual consistency

The operator who just confirmed ready reads that value back: `ConfirmPrinterReady` sets `confirmedReady` and `readyHold` before it returns, and the handler then refreshes the hub. A printer replace that still carries the old bool does not wipe the hold. The hold clears when a later replace echoes the same bool. Two successful posts for one printer: the later post replaces the hold.

A `printingJobId` with no active job body is a running block without a thumbnail. It is not a missing printer. Confirm-ready does not create a printer row that the store does not already have.

A stale printer refresh must not drop the operator's ready value. `readyHold` is that rule. A stale active-job refresh keeps the previous active map. It does not delete current jobs.

### 3. Caching

The cost is MQTT. The hub rebuilds on each coalesced store change, so the printers view cannot call REST for printers, jobs, or telemetry on that path.

Stale copies are acceptable between refreshes: printers, slots, pending jobs, and active jobs at one minute; materials and variants at five minutes; telemetry at one minute. The operator acts on `confirmedReady`, which is covered by the printers clock, so `#data-status` shows `Data is stale` when that clock is old. The operator does not act on the percent, so telemetry age stays off that line.

The active map holds one row per current job. The telemetry map holds one sample per current job id. Both drop an id that is no longer current. One process serves one store, so the maps are not keyed by tenant.

### 4. Concurrency

REST for refresh, confirm-ready, and group matching runs outside the store lock and outside the hub lock. The store lock covers the in-memory replace only. Confirm-ready is idempotent per printer id: the body is that id and the posted bool, and `readyHold` keeps the last successful bool. MQTT and REST replace rows by id. A repeated telemetry refresh replaces that job's one sample.

### 5. Dependency boundaries

The page and the hub depend on `ClientInterface`. The process passes `printago.Store`. Tests pass a fake that implements the interface. `*Client` stays behind the store. The printers page also reads `Session.PrinterStats` for the running percent. A change in percent, minutes left, or print job id refreshes the hub. A temperature-only stat does not.
