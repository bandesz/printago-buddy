# Architecture

`GET /printers` is rendered on the server, like `/queue`. Status and the next job are pure functions. Telemetry is fetched while the page is built.

## Layout

`templates/base.html` lists `#nav-printers` (`Printers`) before the Print Queue link.

`templates/printers.html` is parsed from a clone of the base template, the same way `queue.html` is. It owns its copy of the filament markup (`.material-list`, `.filament-chip`, `.material-name`). The queue template is left as it is.

`#printers` is `display: grid; grid-template-columns: repeat(auto-fill, 240px); gap: 16px`. Each `article.printer` is 240×320, `position: relative`, with the status background from `user-flows.md`. The name is white. The thumbnail inset is `#f8fafc`. `#ready-{id}` sits in the top-right of the article. A disabled checkbox uses `opacity: 0.45`. `.error-overlay` is absolutely positioned across the top of the thumbnail, one line, ellipsis, background `rgba(220,38,38,0.92)`, white text. `.progress` is an 8px bar. `.time-left` is directly under it.

The page does not reload on a timer. `#last-refresh` is not rendered. How blocks update after the first response is specified by a follow-up to live-updates, not by this file.

## Data the handler loads

In order:

1. Printers. On failure, stop. See `error-handling.md`.
2. Slots, materials, and variants. On failure, stop.
3. Pending jobs via the existing `GetPrintJobs`.
4. Active jobs via `GetPrintJobsByStatus` for `printing`, `paused`, and `sending-to-printer`, paginated like pending jobs (`hidden=false`, `limit=200`, `sort=queueOrder`, `include=partBuild`).
5. `GetPrintJob` for each non-empty `printingJobId` that is not already in those lists (`include=partBuild`).
6. Part material assignments for the jobs that will be shown, using the queue page's concurrent fetch. A miss logs a warning and yields an empty assignment list.
7. When the snapshot is non-nil and `Enabled` is true, the next job comes from the plan. Group matching is not called.
8. Otherwise, when at least one printer is online with no current job and the pending list is non-empty, `GroupMatching` for those pending ids, with the same truncation retry as the scheduler. Troubleshoot a group when any verdict has `firstFailedCheck` `tags-match`.
9. Telemetry for each known current job whose status is `printing`, `paused`, `sending-to-printer`, or `failed`.

Printers are sorted with `strings.ToLower(name)`, then id.

## Current job

`PrintingJobID` is a `*string` on `Printer`. Empty and nil mean unset.

When it is set, that job is the current job if the body was loaded. When it is set and the body was not loaded, the printer is running only in the job-load failure path in `error-handling.md`.

When it is unset, the current job is the active job whose `assignedPrinterId` is this printer, taking the first status in `sending-to-printer`, `printing`, `paused`. The tie break is the later `printingStartedAt` (RFC3339), then the greater id. Unparseable `printingStartedAt` sorts before a parseable one. A `failed` job is current only through `printingJobId`.

## Classify

`Classify` in `internal/web` returns one of `offline`, `error`, `running`, `ready`, `unmatched`.

1. `isOnline` false → `offline`.
2. A known current job with status `failed`, or a loaded telemetry whose latest event severity is `error` → `error`.
3. A known current job with status `printing`, `paused`, or `sending-to-printer` → `running`.
4. A next job → `ready`.
5. Otherwise → `unmatched`.

The shown job is the current job for `running` and `error`, the next job for `ready`, and none otherwise. Filament chips come from `JobFilaments` on the shown job. The image `src` is `PreviewURI()`.

`FormatPercent` rounds with `math.Round` and clamps to 0–100. `FormatTimeLeft` uses the rules in Flow 2. `.progress` is rendered only for `running` when telemetry loaded and the latest sample has a non-null percent.

`ErrorOverlay` uses the latest event message when that event's severity is `error` and the message is non-empty, then the job's `errorMessage`, then `Error`.

## Next job

`NextJobs` returns a map of printer id to pending job.

Smart queue on (`Snapshot() != nil && Enabled`): for each plan row with status `assigned`, if that printer is online and has no current job, and the job is still in the pending list, that job is the printer's next job. Two assigned rows for one printer: the lower `queueOrder` wins, then the smaller job id. A row whose job is not pending is skipped. `build_plate_` tags are not reinterpreted. `PreviewEdges` is not called.

Smart queue off: walk pending jobs that have no `parentJobId`, by `queueOrder` ascending, then id ascending. A printer who is online with no current job receives the first job for which `PreviewEdges` includes that printer. A printer keeps the first job it receives. Several printers can receive the same job.

A pending job that is missing from the group-matching groups has no edge.

## Preview edges

`PreviewEdges` lives in `internal/smartqueue` next to `Edges`. `Edges` is unchanged and the smart queue poll still calls `Edges`.

`PreviewEdges` returns every edge `Edges` returns, plus an edge `Edges` refuses when the only reason is tags that this preview ignores:

- A failing comparison whose key starts with `build_plate_` is ignored.
- A failing comparison whose key is `user.tags` is ignored when the requirement is an `&=` list and every token the printer's `Tags` do not contain starts with `build_plate_`. Tokens are the comma-separated pieces after `&=`. A token the printer lacks that does not start with `build_plate_` still fails the comparison.
- A `user.tags` value that is not empty and does not start with `&=` is not ignored.

Material, bed, profile, and the other non-tag failures still refuse the edge. `enabled`, `online`, `in-maintenance`, and `available` still remove the printer. `available` means the printer is busy with another job. `ready`, `staggered-start-hold`, and `subscription-slots` still allow an edge, as they do for `Edges`.

## Client methods

`ClientInterface` gains:

- `ConfirmPrinterReady(ctx, printerID string, ready bool) error`
- `GetPrintJob(ctx, id string) (PrintJob, error)`
- `GetPrintJobsByStatus(ctx, status string) ([]PrintJob, error)`
- `GetPrintJobTelemetry(ctx, id string) (PrintTelemetry, error)`

`CachingClient` forwards each call uncached.

`PrintJob` gains `AssignedPrinterID *string`, `ErrorMessage *string`, and `PrintingStartedAt *string`. Existing pending-job decoding leaves them nil when absent.

`PrintTelemetry` holds the sample with the greatest `t` (`Percent` and `TimeRemaining` as `*float64`, nil when null or when no sample exists) and the event with the greatest `t` (`Severity`, `Message`, `At`). Other telemetry fields are ignored.
