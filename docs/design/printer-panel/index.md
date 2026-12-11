# Printer panel

## Implementation status
**Status:** complete
**Review fixes:** `cc344a0`

Status badges, a bottom error line, and a click panel on the printers page. The panel shows the job, temperatures, chamber light, and pause, resume, and stop.

`user-flows.md` is the behaviour contract. If another file in this directory disagrees with it, this index and `user-flows.md` win, then the other file is updated to match.

This design supersedes two non-goals in [printers-page](../printers-page/): the block is still not a navigation link, and the panel is not a new page. Cancel, pause, and resume on this page are in scope here. `data-status` stays `offline`, `error`, `running`, `ready`, or `unmatched`. Printing, Paused, and Sending are badge words on a `running` card.

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees, in order |
| [public-surface.md](public-surface.md) | The five new posts |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands, tests |

## Problem

The printers page shows a colour bar and, for an error, a one-line message across the top of the thumbnail. The operator cannot read the status as text, cannot open one printer for temperatures and the job, and cannot pause, resume, stop, or switch the chamber light without leaving for Printago.

## Decisions

1. **Badge text, same floor status.** `.status-badge` reads Offline, Error, Printing, Paused, Sending, Ready, or Unmatched. `data-status` and the top-bar colours stay as [printers-page](../printers-page/) defined them. Printing, Paused, and Sending share the running blue bar.
2. **Error line on the bottom of the thumbnail.** Same message rules as `ErrorOverlay`. Two lines, then an ellipsis. The full text is the element's `title`.
3. **One dialog outside the live region.** Each card carries `<template id="panel-{printerId}">`. A click copies it into `#printer-panel`. A snapshot replaces `#printer-panel-body` and leaves `#printer-panel-error` in place. The dialog is not a URL.
4. **Job actions when a current job exists.** Pause, resume, and cancel use the print-job endpoints. Stop asks `Cancel this job?`.
5. **Printer commands when no current job exists.** Pause, resume, and stop use `POST /v1/printer-commands/send`. Stop asks `Stop the printer?`. Ready, Unmatched, and Offline all offer them.
6. **Chamber light only.** One toggle. Work light is not shown and `light=work` is rejected.
7. **Temperatures and the chamber light ride the printer stat already in memory.** A message that changes percent, minutes left, or print job id schedules one 200ms notify and does not also schedule a stat notify. A later message that changes only a heater or `ChamberLight` schedules one notify. The first stat-only notify waits 200ms. Each later one waits until 5 seconds after the previous stat-only fire. `TestPrintProgressNotify` still sees a single call within its one-second wait when nozzle temperature changes and percent does not.

## Assumptions

- The badge sits in `.printer-head`, to the left of the ready checkbox. `.printer-name` is one line and truncates. The card stays 240×320.
- A `running` card with no job status word (the degraded block) says **Running**.
- Part name, else label, else `Print job`.
- Temperatures prefer `data.temperatures` when that key is present, including when it is empty. Otherwise `data.temps`. Whole degrees via `math.Round`. Both values render `210° / 220°`. Current only renders `210°`. Target only renders `— / 220°` (em dash). Index 0 is `Nozzle`, `Bed`, or `Chamber`. A later index uses that label plus a space and the index plus one, so index 1 is `Nozzle 2` and index 2 is `Nozzle 3`. Bed and chamber use the same numbering. Order is nozzle, bed, chamber, then index. Unknown keys are ignored.
- Chamber light prefers `data.lights.light_chamber`, else `data.lights.chamber`. `on` is checked. `off` and any other value are unchecked. A missing light is unchecked. Work-light keys are ignored.
- Latest temperatures and chamber light still render when the printer is offline.
- The server does not check that a posted job id is the printer's current job.
- Pause and resume of a job are disabled while the badge is Error. Stop stays enabled whenever a current job exists.
- Printer-command buttons are all enabled when there is no current job, including Offline.
- After a successful chamber-light post, the toggle keeps that state until a later stat reports the same value. A stat that still has the old value does not flip it back. A failed post does not set that hold, and the checkbox returns to the state before the click.
- After a successful job pause, readers of that active job see `paused` until a later payload's status is `paused`. Resume holds `printing` the same way. Cancel keeps today's delete of that job from the pending and active maps.
- Panel action errors render in `#printer-panel-error`, not in the `#printers-live` banner. The ready checkbox still uses that banner.
- A panel error stays until the next successful panel post or until the panel closes. A snapshot does not clear it.
- The first temperature-or-light notify in a process waits 200ms. Later ones wait until 5 seconds after the previous such fire. `SetStatNotifyInterval` overrides that 5 seconds in tests.

## Non-goals

- No work light, fan, camera, temperature setting, or filament editor.
- No printer-command pause, resume, or stop while a current job exists.
- No retry of a failed job.
- No new page and no change to `/`, `/queue`, or `POST /cancel-job`.
- No change to `data-status`, progress formatting, or time-left formatting.
- The saved OpenAPI file is not edited by hand.

## Architecture

`BadgeText` maps the existing floor status plus the current job status to the badge word. The card template renders it. `ErrorOverlay` is unchanged. The overlay CSS anchors to the bottom and clamps to two lines.

`parsePrinterStat` fills `PrinterStat.Heaters` and `PrinterStat.ChamberLight` from the raw payload. The printers view reads those fields when it builds each `<template id="panel-{id}">`. `#printer-panel` lives in the printers page template, outside `#printers-live`. `live.js` copies the template into `#printer-panel-body`, ignores clicks that start on `input`, `button`, `a`, or `form`, and on a snapshot refreshes the open body or closes the panel when that template is gone.

Job pause and resume go through `ClientInterface`. When that id is already in the active map, the store sets `jobStatusHold` and that job's `Status` before it returns. An id that is not in the active map does not create a row. An active-job replace, including `RefreshActivePrintJobs` and an MQTT upsert, that still carries the old status keeps the held status. A replace that carries the held status clears the hold. `GetActivePrintJobs`, `GetPrintJob`, `CurrentJob`, and `Classify` see the held status. The queue page reads the pending map.

Printer commands and the chamber light go through `ClientInterface` to `POST /v1/printer-commands/send`. The chamber-light hold lives on `Server`, next to the ready generation, because the light is on the session stat rather than the store. `BuildPrintersView` applies the hold while rendering and clears it when the stat matches.

A panel form posts with `X-Buddy-Inline: 1`. `422` writes `#printer-panel-error`. `204` clears it and the handler refreshes the hub. `document.onsubmit` already skips a submit whose confirm dialog returned false.

## Production checks

### 1. Graceful shutdown

N/A — this design adds no process. The five posts use a 10 second timeout on the request context, the same bound as confirm-ready and cancel. `Hub.Refresh` after a successful post uses a 10 second background context, the same bound as cancel. The stat notify is an `time.AfterFunc` on the existing session and stops being invoked once `Run` has returned only because the process is exiting. The timer itself does not own a loop.

### 2. Eventual consistency

The operator who just paused or resumed reads that job status back: the store sets `Status` and `jobStatusHold` before the handler returns, then the handler refreshes the hub. A later active-job payload that still has the old status does not clear the hold. The hold clears when a later payload's status equals the hold. Two successful posts for one job: the later post replaces the hold.

The operator who just set the chamber light reads that toggle back: `Server` stores the hold before the handler returns. A stat that still has the old value does not clear it. The hold clears when `ChamberLight` equals the held `on` or `off`. Two successful light posts: the later post replaces the hold.

Cancel deletes the job from the pending and active maps on success, which is the existing read-your-writes rule. A printer command pause, resume, or stop does not change the badge. Success is the absence of `#printer-panel-error`. The badge moves only when a later job or stat says so.

A stale stat must not present the old chamber light as the operator's latest successful post. The light hold is that rule.

### 3. Caching

The cost is MQTT. Temperatures and the chamber light are fields on the printer stat the session already stores, one stat per printer that has reported. The map drops nothing new. The 5 second notify keeps a temperature tick from rebuilding the printers view on every message. Stale temperatures are acceptable for those 5 seconds. The operator does act on the chamber light, so the light hold, not the stat, is what the toggle shows after a successful post.

`jobStatusHold` is one status string per paused or resumed job id. It lives until the payload echoes it or the job is deleted. One process serves one store, so the holds are not keyed by tenant.

### 4. Concurrency

REST for pause, resume, cancel, printer commands, and the light runs outside the store lock and outside the hub lock. The store lock covers the in-memory status replace and the hold write only. A repeated pause sends pause again. Printago is the reconciler. The job id plus the held status is the idempotency record for what this process shows. The printer id plus the held light is the same for the chamber toggle.

### 5. Dependency boundaries

The page and the hub depend on `ClientInterface`. The process passes `printago.Store`. Tests pass fakes that implement the interface. `*Client` stays behind the store. New methods are `PausePrintJob`, `ResumePrintJob`, `SendPrinterCommand`, and `SetChamberLight`. The printers page reads `Session.PrinterStats` for heaters and `ChamberLight`.
