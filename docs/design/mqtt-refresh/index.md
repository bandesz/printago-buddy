# MQTT refresh

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on pending-only refresh and delayed disconnect warnings throughout this design.

After the connect snapshot, printers, slots, materials, variants, part assignments, and job rows stay on MQTT. The background loop reads pending print jobs once a minute so `partBuild` can refresh. It does not read the other collections, and it does not read telemetry. `#data-status` follows the broker connection.

`user-flows.md` is the behaviour contract. If another file in this directory disagrees with it, `user-flows.md` wins and the other file is updated.

This supersedes the background-refresh and stale-clock rules in [mqtt-store](../mqtt-store/) and the telemetry-poll rules in [printers-page](../printers-page/). The connect snapshot, the MQTT apply rules, the socket, and the printers page colour order stay in force except where these flows say otherwise. Group matching, troubleshoot, and store settings stay on their current calls.

## Implementation status

**Status:** complete

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees on `/queue` and `/printers` |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |

## Problem

`Store.Run` re-reads printers, slots, materials, variants, part assignments, and active jobs on a timer, and it GETs telemetry for every active job. Those collections already arrive on MQTT. Printer-stats already carry print percent and time left. The hourly Printago cap counts every one of those calls. The minute reads also exist so `#data-status` stays empty while nothing has changed.

## Decisions

1. **Connect, then snapshot, then MQTT.** The session still subscribes and buffers, `Connected` still reads each entity collection once, and the buffer is still applied after that snapshot. That snapshot is the consistent copy.
2. **One periodic read.** `Store.Run` refreshes pending print jobs every minute. It does not refresh printers, slots, materials, variants, part assignments, or active jobs. There is no five-minute loop.
3. **`partBuild` still comes from that pending read.** An MQTT print-job message that omits `partBuild`, `buildThumbnailUri`, or `thumbnailUri` keeps the stored value. A job that has left the pending list keeps that value until a later message includes it or the next connect snapshot replaces it.
4. **The stale line is the broker.** After print jobs, printers, slots, materials, and variants have each succeeded once, `#data-status` is empty while apply is unpaused. It is `Data is stale` when apply is paused because the broker dropped and that drop is more than one minute old. Collection clocks do not change the text.
5. **No telemetry poll.** `Connected` and `RefreshActivePrintJobs` do not call `GetPrintJobTelemetry`. Progress comes from printer-stats. A block is `error` only when the current job status is `failed`. The overlay is `errorMessage`, then `Error`.

## Assumptions

- The down threshold is one minute, the existing short interval. An age equal to one minute is not stale. `now.Sub(lostAt) > refreshShortInterval`.
- `ConnectionLost` records `lostAt` from the store clock. The opening pause inside `Connected` does not set or clear `lostAt`. `lostAt` clears only when `Connected` unpauses after a snapshot commit.
- Process start is paused with `lostAt` unset. That pause does not become `Data is stale`, including when the five gating collections have succeeded and the clock jumps.
- A `Connected` call that returns without unpausing leaves `lostAt` in place.
- A reconnect snapshot that fails for a collection which already has rows keeps those rows, unpauses, clears `lostAt`, and leaves `#data-status` empty.
- Before the five gating collections have each succeeded, the text is empty even if `lostAt` is older than one minute.
- The pending-job refresh uses a 10 second timeout derived from the `Run` context. Cancel of that context aborts the call.
- The one-second status loop stays and announces when `DataStatusText` changes.
- `RefreshPrinters`, `RefreshPrinterSlots`, `RefreshMaterials`, `RefreshMaterialVariants`, `RefreshPartAssignments`, and `RefreshActivePrintJobs` stay callable. The loop does not call them.
- `Client.GetPrintJobTelemetry` stays on the client. The store stops calling it.
- A printer-stat with a nil percent leaves `.progress` and `.time-left` absent. There is no telemetry fallback.
- `Classify` no longer takes a telemetry event. `ErrorOverlay` no longer takes one. `runningProgress` takes only the printer-stat.
- Group matching, matching troubleshoot, store settings, tag writes, and `RunQueue` are unchanged.
- The filament tagger still reads the store and patches a printer only when its filament tags change.

## Non-goals

- No change to group matching, troubleshoot, or store settings.
- No change to the connect snapshot's entity reads, other than skipping telemetry.
- No new MQTT subscription and no edit of `docs/printago-api-swagger.json`.
- No removal of the refresh methods, the telemetry client method, or the telemetry cache type.
- No change to confirm-ready, job controls, plugs, or the smart queue poll interval.

## Public surface

No public surface change. `GET /queue`, `GET /printers`, and `GET /live` stay as they are. `#data-status` and the `data-status` frame still carry an empty string or `Data is stale`.

## Architecture

`ConnectionLost` sets `paused` and `lostAt`. `Connected` still pauses and bumps the generation at the start, reads printers, slots, materials, variants, pending jobs, active jobs, and part assignments outside the lock, and skips `fetchTelemetry`. On commit it writes the rows it read, unpauses, and clears `lostAt`. A generation mismatch returns without clearing `lostAt`.

`DataStatusText` returns `""` until print jobs, printers, slots, materials, and variants have each succeeded. After that it returns `Data is stale` only when `paused` is true, `lostAt` is set, and the store clock is more than one minute past `lostAt`. Otherwise it returns `""`.

`Run` starts two loops on the existing context: pending print jobs every short interval, and the status announcer every status interval. The pending call uses a 10 second timeout child of that context. The long loop is gone.

`RefreshActivePrintJobs` still replaces active rows and does not call `GetPrintJobTelemetry`. `printerCard` does not read the telemetry cache. `Classify` returns `error` only for a current job whose status is `failed`, after the existing offline check and before the running check. `ErrorOverlay` returns the job `errorMessage` when it is non-empty, otherwise `Error`. `runningProgress` formats the printer-stat percent and converts that stat's minutes to the existing time-left text.

## Error handling

- A failed pending-job refresh keeps the previous jobs and `partBuildAt`, does not call `OnChange`, and leaves `#data-status` empty while the broker is up.
- A dropped or unparseable MQTT message does not change rows.
- A `Connected` generation mismatch discards that snapshot and leaves the down clock running.
- A snapshot that fails before any gating collection has succeeded still surfaces the existing `Failed to load…` banner. `#data-status` stays empty.
- A missing printer-stat percent hides `.progress` and `.time-left`. A failed job with an empty `errorMessage` shows `Error`.

## Production checks

1. **Graceful shutdown.** `SIGINT` and `SIGTERM` already cancel the context passed to `Store.Run`. Both loops return on that cancel. The pending-job GET uses a 10 second timeout derived from that context, so cancel unblocks it. This change adds no process and no second stop path.
2. **Eventual consistency.** The connect snapshot is the consistent copy. A missed QoS 0 entity stays as last applied until the next successful snapshot. The minute pending read reconciles pending jobs, including `partBuild`, and the existing touched-id merge still keeps an MQTT write that landed during that read. A running job's `partBuild` can lag with `#data-status` empty. That lag is the last shown chips and thumbnail, not a deleted job and not a successful action. Operator writes still use the existing holds.
3. **Caching.** The store remains the in-memory copy that protects the Printago cap. MQTT-backed collections live until the next connect snapshot replaces them. One row per id, one store per process. Pending `partBuild` is at most a minute old. A running job's `partBuild` is as of the last message or snapshot that included it. The operator looks at those chips. The stale line does not flag them while the broker is up, which is the rule in Flow 1 and Flow 2.
4. **Concurrency.** `lostAt` and `paused` change under the store mutex, and that section does not cover the pending GET. The refresh still merges after the call returns. A repeated pending read replaces by job id. A repeated `ConnectionLost` moves `lostAt` to the latest drop.
5. **Dependency boundaries.** Callers stay on `ClientInterface`. Tests keep the existing fake client and `SetNow`. No new dependency.
