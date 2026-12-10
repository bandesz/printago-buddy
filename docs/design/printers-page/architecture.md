# Architecture

`GET /printers` and the printers half of the hub render from `printago.Store` plus the smart queue snapshot. Status and the next job are pure functions. Telemetry is a cached sample, not a fetch during render.

## Layout

`templates/base.html` lists `#nav-printers` (`Printers`) before the Print Queue link. `body` carries `data-live-page` and `data-live-root`.

`templates/printers.html` is parsed from a clone of the base template, the same way `queue.html` is. It owns its copy of the filament markup (`.material-list`, `.filament-chip`, `.material-name`). The queue template is left as it is, except for the two `body` attributes.

`#live-status` and `#data-status` sit outside `#printers-live`, in that order, the same way they sit outside `#queue-live`.

`#printers` is `display: grid; grid-template-columns: repeat(auto-fill, 240px); gap: 16px`. Each `article.printer` is 240×320, `position: relative`, white, with the status bar from `user-flows.md`. The name is dark. The thumbnail inset is `#f8fafc`. `#ready-{id}` sits in the top-right of the article. A disabled checkbox uses `opacity: 0.45`. `.error-overlay` is absolutely positioned across the top of the thumbnail, one line, ellipsis, background `rgba(220,38,38,0.92)`, white text. `.progress` is an 8px bar. `.time-left` is directly under it.

The page does not render `#last-refresh` and its script does not call `location.reload()`.

## What the view reads

`BuildPrintersView` calls, in order, and stops at the first error:

1. `GetPrinters`.
2. `GetPrinterSlots`.
3. `GetMaterials`.
4. `GetMaterialVariants`.
5. `GetPrintJobs` (pending).
6. `GetActivePrintJobs`.

Printers come first so a later job-load failure can still paint the degraded blocks in Flow 9. A slots, materials, or variants failure stops before that and paints no blocks.

Then, without a further REST call:

7. `GetPartMaterialAssignments` for each shown job. An unknown part returns an empty slice and a nil error. The filament list is empty. No banner.
8. `GetPrintJobTelemetry` for each current job. A missing id returns a zero sample and a nil error. `.progress` stays hidden. No banner.
9. The smart queue snapshot.
10. Group matching only when smart queue is off and the match key in `index.md` differs from the last attempt.

Printers are sorted with `strings.ToLower(name)`, then id.

A getter error uses `error-handling.md`. When a previous printers view exists, that view's articles stay and the banner is the new error. The first view has no articles to keep.

`ClientInterface` does not gain a status method. The printers page uses the `SetDataStatus` function the queue page already uses.

## Printer fields

`Printer` gains `IsOnline bool`, `ConfirmedReady bool`, and `PrintingJobID *string`.

`GetPrinters` on `*Client` decodes them. The store already unmarshals printer entities into `Printer`, so MQTT apply and the printer refresh store them. An omitted field or a JSON null `printingJobId` follows `index.md`. Callers that only read `ID`, `Name`, and `Tags` are unchanged: the filament tagger, the scheduler, and the queue matcher.

## Confirm-ready hold

`ConfirmPrinterReady(ctx, printerID string, ready bool) error` is on `ClientInterface`.

`*Client` sends `PATCH /v1/printers/confirm-ready`.

`Store.ConfirmPrinterReady` calls the inner client. On a non-nil error it leaves the stored printer and `readyHold` unchanged. On nil, when that id is already stored, it sets `ConfirmedReady` and `readyHold[id]` to `ready`. It does not insert a printer. The lock is not held across the PATCH.

A later printer replace (MQTT entity or REST refresh) writes the held bool back onto that printer when the decoded `confirmedReady` differs. When the decoded value equals the hold, the hold is deleted and the decoded value stays. The next replace then applies as usual.

## Active jobs

`GetPrintJobs` stays the pending map. Its writers stay the pending REST merge, MQTT apply into that map, and `CancelPrintJob`. Its readers stay `Store.GetPrintJobs`, the scheduler's two `GetPrintJobs` calls, and `BuildQueueView`. An active-only job is absent from that slice.

`GetActivePrintJobs(ctx) ([]PrintJob, error)` is on `ClientInterface`.

`*Client.GetActivePrintJobs` requests `status=printing`, then `paused`, then `sending-to-printer`, each with `hidden=false`, `limit=200`, `sort=queueOrder`, and `include=partBuild`, and follows `offset` the way `GetPrintJobs` does. It does not request `status=failed`.

`*Client.GetPrintJob` sends `GET /v1/print-jobs/{id}?include=partBuild`.

`*Client.GetPrintJobsByStatus` is the one-status helper those two use. The printers view does not call `GetPrintJob` or `GetPrintJobsByStatus`.

`Store.GetActivePrintJobs` returns copies of the active map, ordered by `queueOrder` then id. It does not call REST. Before the first attempt the error is `active print jobs not loaded`. After a failed first attempt the error is that REST error.

`Store.GetPrintJob` returns the active row, else the pending row. A miss returns `print job not found` and does not call REST.

The connect snapshot and the one-minute refresh, after printers and pending jobs:

1. Call `inner.GetActivePrintJobs`.
2. For each stored printer with a non-empty `printingJobId` that is not in that result, call `inner.GetPrintJob`. A 404 omits that id and does not fail the refresh. Any other error fails the refresh.
3. On failure, keep the previous active map, the previous clock, and the previous telemetry samples.
4. On success, merge like pending jobs: an id touched by MQTT during the read keeps the stored active row; other returned ids replace; an id in neither set is removed. Set the active-job `restAt`.

MQTT print-job apply still writes the pending map exactly as it does today. It also updates the active map:

- Status `printing`, `paused`, `sending-to-printer`, or `failed` upserts that id in the active map. Absent `partBuild`, `buildThumbnailUri`, and `thumbnailUri` keys keep the stored values, the same rule as the pending map.
- A status field that is present and is none of those four removes the id from the active map.
- A `changes` merge that does not mention `status` leaves the id's active membership as it was.
- DELETE removes the id from both maps.

Pending REST merge does not remove active rows. `CancelPrintJob` removes the id from both maps when Printago accepts the cancel.

The part-assignment refresh includes part ids from the active map as well as the pending map. Any failure keeps the previous assignment map and does not move that clock.

`DataStatusText` ignores the active-job clock until that collection has succeeded once. After that, the newer of its `restAt` and `mqttAt` older than one minute makes the text `Data is stale`, on `/queue` and on `/printers`. The readers are the queue `#data-status` element and the `data-status` frame. They still print that string and nothing else.

## Telemetry cache

`GetPrintJobTelemetry(ctx, id string) (PrintTelemetry, error)` is on `ClientInterface`.

`*Client` sends `GET /v1/print-jobs/{id}/telemetry`. `PrintTelemetry` holds the sample with the greatest `t` (`Percent` and `TimeRemaining` as `*float64`, nil when null or when no sample exists) and the event with the greatest `t` (`Severity`, `Message`, `At`). No events yields a nil latest event. Other telemetry fields are ignored.

`Store.GetPrintJobTelemetry` returns the cached sample. A missing id returns the zero value and a nil error. It does not call REST.

After a successful active-job merge, the refresh calls `inner.GetPrintJobTelemetry` for each active job whose status is `printing`, `paused`, `sending-to-printer`, or `failed`. One id's error keeps that id's previous sample and does not block the others. Ids that are no longer current are dropped. This clock does not affect `DataStatusText`. A successful active refresh calls `OnChange` when the active rows or any sample changed. `main` already sets `OnChange` to `Hub.Refresh`.

## Current job

`PrintingJobID` empty and nil mean unset.

When it is set and that job is in the active collection, that job is the current job. When it is set and the body is missing, the printer is running only in the job-load failure path in `error-handling.md`.

When it is unset, the current job is the active job whose `assignedPrinterId` is this printer, taking the first status in `sending-to-printer`, `printing`, `paused`. The tie break is the later `printingStartedAt` (RFC3339), then the greater id. Unparseable `printingStartedAt` sorts before a parseable one. A `failed` job is current only through `printingJobId`.

## Classify

`Classify` in `internal/web` returns one of `offline`, `error`, `running`, `ready`, `unmatched`.

1. `isOnline` false → `offline`.
2. A known current job with status `failed`, or a cached telemetry event whose severity is `error` → `error`.
3. A known current job with status `printing`, `paused`, or `sending-to-printer` → `running`.
4. A next job → `ready`.
5. Otherwise → `unmatched`.

The shown job is the current job for `running` and `error`, the next job for `ready`, and none otherwise. Filament chips come from `JobFilaments` on the shown job. The image `src` is `PreviewURI()`.

`FormatPercent` rounds with `math.Round` and clamps to 0–100. `FormatTimeLeft` uses the rules in Flow 2 and takes seconds. `.progress` is rendered only for `running`. The live printer-stat wins when its `printJobId` is the current job and its percent is non-null; its `timeRemaining` is minutes and is converted to seconds. Otherwise the cached telemetry sample is used, and its `timeRemaining` is already seconds. A null percent from both sources hides `.progress` and `.time-left`.

`ErrorOverlay` uses the latest event message when that event's severity is `error` and the message is non-empty, then the job's `errorMessage`, then `Error`.

## Next job

`NextJobs` returns a map of printer id to pending job.

Smart queue on (`Snapshot() != nil && Enabled`): for each plan row with status `assigned`, if that printer is online and has no current job, and the job is still in the pending list, that job is the printer's next job. Two assigned rows for one printer: the lower `queueOrder` wins, then the smaller job id. A row whose job is not pending is skipped. `build_plate_` tags are not reinterpreted. `PreviewEdges` is not called. Group matching is not called.

Smart queue off: walk pending jobs that have no `parentJobId`, by `queueOrder` ascending, then id ascending. A printer who is online with no current job receives the first job for which `PreviewEdges` includes that printer. A printer keeps the first job it receives. Several printers can receive the same job.

A pending job that is missing from the group-matching groups has no edge.

The view stores the last match key and the last groups or the last error. An equal key reuses them and does not call `GroupMatching` or `MatchingTroubleshoot`. A failed attempt stored for that key keeps Flow 4's banner and leaves idle printers on Flow 5 until the key changes.

## Preview edges

`PreviewEdges` lives in `internal/smartqueue` next to `Edges`. `Edges` is unchanged and the smart queue poll still calls `Edges`.

`PreviewEdges` returns every edge `Edges` returns, plus an edge `Edges` refuses when the only reason is tags that this preview ignores:

- A failing comparison whose key starts with `build_plate_` is ignored.
- A failing comparison whose key is `user.tags` is ignored when the requirement is an `&=` list and every token the printer's `Tags` do not contain starts with `build_plate_`. Tokens are the `|`-separated pieces after `&=`. A token the printer lacks that does not start with `build_plate_` still fails the comparison.
- A `user.tags` value that is not empty and does not start with `&=` is not ignored.

Material, bed, profile, and the other non-tag failures still refuse the edge. `enabled`, `online`, `in-maintenance`, and `available` still remove the printer. `available` means the printer is busy with another job. `ready`, `staggered-start-hold`, and `subscription-slots` still allow an edge, as they do for `Edges`.

## Hub

`GET /live` accepts `page=queue` and `page=printers`. Each connection records its page.

`Hub.Refresh` builds the queue view and the printers view without holding the hub lock across those reads or across group matching. A printers failure does not replace the queue view, and a queue failure does not replace the printers view.

Queue sockets receive the queue diff. Printer sockets receive `PrintersDiff`. Both receive a `data-status` frame when the text changed. Opening a socket still sends the snapshot for that page, then one `data-status` frame.

`PrintersDiff` returns one `snapshot` when the previous printers view is nil, the banner text differs, or the grid appears or disappears. Otherwise it returns `remove` for printer ids that disappeared, then `upsert` for articles whose `html` or `before` changed. Upserts are in reverse display order. `before` is the next printer id, or `""` when the article is last.

`html` for a snapshot is the outer HTML of `<div id="printers-live">`. `html` for an upsert is the outer HTML of `<article id="printer-{id}">`.

A successful ready post starts `Hub.Refresh` on a 10 second background context after the response is committed, the same way cancel does. The post handler does not wait for the frame.

## Script

`templates/live.js` reads `data-live-page` and `data-live-root`. When the attributes are missing, the page is `queue` and the root is `queue-live`, so the existing queue script tests stay on `/live?page=queue`.

`liveApplySnapshot` replaces the element whose id is the root. `liveSetActionError` reads and writes `.error` inside that root. On the printers page, `liveApplyUpsert` and `liveApplyRemove` use `#printer-{id}` and insert into `#printers`. On the queue page they stay `#job-{id}` and the section rules.

`document` `submit` still sends `X-Buddy-Inline: 1`. A ready form has no `halfLife` field, so a `204` only clears the action error. The checkbox moves when the frame arrives. A second submit from the same form is ignored while its fetch is in flight.
