# Printers page

A printers floor page at `/printers`, first in the left nav. Each printer is a fixed block. The block colour is the printer's status. A running printer shows the current job. An idle printer with a next job shows that job.

`user-flows.md` is the behaviour contract. If another file disagrees with it, this index and `user-flows.md` win, then the other file is updated to match.

## Implementation status
**Status:** blocked
**Blocked on:** [live-updates](../live-updates/)
**Progress:** not started

Do not implement `/printers` from this design until a follow-up specifies how blocks update on the live socket. The 10-second reload is withdrawn.

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees, in order |
| [public-surface.md](public-surface.md) | `GET /printers`, `POST /printers/ready` |
| [architecture.md](architecture.md) | Status, next job, telemetry, page render |
| [error-handling.md](error-handling.md) | What the page shows when a Printago call fails |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

The queue page lists jobs. It does not show, at a glance, which printer is offline, printing, failed, or waiting on a next job. The operator has to open Printago for that floor view.

## Decisions

1. **Server-rendered HTML.** `GET /printers` returns the blocks. The page does not reload on a timer. Live updates wait on [live-updates](../live-updates/). There is no browser MQTT client.
2. **Colour order.** Offline, then error, then running, then a next job, then no job. The ready toggle does not change the colour. It is disabled only while the block is running.
3. **Progress comes from job telemetry.** The latest sample's `percent` and `timeRemaining` (seconds) fill the bar. The page fetches telemetry while rendering, for the current job of a printer that is running or in error.
4. **Next job.** With smart queue on, the block shows that printer's plan assignment. With smart queue off, it shows the earliest pending job the smart queue would allow on that printer, and the same job can show on every idle printer that can run it. A tag whose name starts with `build_plate_` does not block this preview. The smart queue plan and `Edges` stay unchanged.
5. **The corner toggle is Printago confirmed-ready.** `POST /printers/ready` calls `PATCH /v1/printers/confirm-ready`. `/` still redirects to `/queue`.
6. **Pending-job fetch stays pending-only.** Active and single-job reads are new client methods.

## Assumptions

- Block size is 240×320 pixels, gap 16 pixels, wrapping left to right. The status colour is the card background (`offline` `#94a3b8`, `running` `#2563eb`, `ready` `#16a34a`, `unmatched` `#ea580c`, `error` `#dc2626`). The thumbnail sits on a `#f8fafc` inset.
- Names sort A–Z ignoring case, then by printer id.
- Percent rounds with `math.Round` and clamps to 0–100. `42.5` renders `43%`. `-1` renders `0%`. `140` renders `100%`.
- Time left drops leftover seconds. `0` and any negative value render `0m`. `1`–`59` render `<1m`. `90` renders `1m`. `3600` renders `1h 0m`. `4332` renders `1h 12m`.
- A printer with `enabled` false is still listed and uses the same colour rules.
- `isOnline` false is offline even when `printingJobId` is set.
- The current job is `printingJobId` when that id is non-empty. Otherwise it is the assigned job in status `sending-to-printer`, then `printing`, then `paused`. Tied jobs use the later `printingStartedAt`, then the greater id. A `failed` job is current only when `printingJobId` points at it.
- Historical failed jobs are not listed.
- A missing telemetry sample percent hides `.progress` and `.time-left`. A percent with a null `timeRemaining` shows the bar and hides `.time-left`.
- The latest telemetry event is the event with the greatest `t`. An older error event does not make the block red when a later event is not an error.
- Overlay text is that latest error event's message when it is non-empty, otherwise `errorMessage` on the job, otherwise `Error`.
- Slots, materials, or variants failing to load uses the queue page's early return: the banner is shown and there are no blocks.
- A part-assignment miss logs a warning and leaves that job's filament list empty. It does not add a banner.
- A `?error=` query is shown on the first response. This design does not reload the document.
- The daemon still has no login.
- `user.tags` that is not an `&=` list is not treated as a build-plate exception.
- A nil plan snapshot is smart queue off. A plan with `Enabled` true still supplies next jobs when `Err` is non-empty.

## Non-goals

- No browser MQTT client and no slicer-progress topic. Daemon MQTT belongs to live-updates.
- No change to smart queue assignment, reservations, or `Edges`.
- No printer detail page. The block is not a link.
- No cancel, prioritize, or filament editor on this page.
- No display of loaded spools except through the job's filament chips.
- No natural numeric sort (`Printer 2` before `Printer 10` is not required).
- The saved OpenAPI file is not edited by hand.
- `/` does not start opening `/printers`.

## Batches

1. **Printago reads** — printer status fields, confirm-ready, active and single job reads, telemetry.
2. **Block decision** — colour, progress text, preview edges, next job.
3. **Printers page** — nav, blocks, ready toggle, load failures. Not started. Blocked on live-updates.
