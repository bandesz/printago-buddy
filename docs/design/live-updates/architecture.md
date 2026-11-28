# Architecture

Printago MQTT and REST stay in the daemon. The browser renders Go HTML and applies fragments.

## Session

Package `internal/realtime`.

`Session.Run(ctx, dialer)` connects to `mqtts://realtime.printago.io:8883` with the client id from `index.md`. The library is `github.com/eclipse/paho.mqtt.golang`. If that library rejects the `mqtts` scheme, the constructor translates it to the scheme the library dials, and the test asserts the translated string. The suffix and the client id do not change across reconnects. Auto-reconnect and connect-retry are on. The connect-retry interval is 5 seconds. Clean session is true. Subscriptions are QoS 0:

- `stores/{storeId}/printer-stats/#`
- `stores/{storeId}/entities/print_jobs`
- `stores/{storeId}/entities/printers`
- `stores/{storeId}/entities/printer_slots`
- `stores/{storeId}/entities/materials`
- `stores/{storeId}/entities/material_variants`
- `stores/{storeId}/entities/part_material_assignments`

`OnConnect` subscribes again. A dial or broker error is logged. `Run` returns when `ctx` is cancelled. It does not call `os.Exit`.

`main` starts `Run` on a goroutine with the process context and cancels that context on SIGINT and SIGTERM, alongside the scheduler. The refetch function `main` passes is `Hub.Refresh`. `Invalidate` still runs inside the session, before that function.

## Messages

A printer-stats payload with a non-empty `printerId` replaces that printer's `PrinterStat`:

- `PrinterID`, `State`, `IsOnline`, `ReceivedAt`, `ExpiresAt`
- `Raw`, the original JSON object

An empty payload, invalid JSON, or a missing `printerId` is dropped. Printer-stats do not refetch REST. `Session.PrinterStats()` returns a copy of the stored stats. Nothing in this design renders them.

An entity message is classified by the exact topic. One of the six entity topics schedules a refetch. Any other topic does not. The entity JSON is not decoded.

## Refetch

`CachingClient.Invalidate()` drops the cached printers, slots, materials, variants, and part assignments. The next read of each calls the inner client. `GetPrintJobs` stays uncached, as it is today.

Signals inside the coalesce window (200ms in production) cause one refetch. The refetch calls `Invalidate`, then builds a queue view. A printer-stats message does not start that window.

`handleQueue` renders `#queue-live` from `BuildQueueView`, the same function the hub uses. When the `error` query is non-empty, that first response prepends the query text to `.error` the way `queueBanner` does today. The hub snapshot does not include the query text.

`Hub.Refresh(ctx)` runs one refetch and then diffs. Tests call it after changing the fake client.

The view builder reads, in order, and stops at the first error: `GetPrintJobs`, `GetPrinters`, `GetPrinterSlots`, `GetMaterials`, `GetMaterialVariants`. A part-assignment miss logs a warning and leaves that job's filament list empty. It does not add a banner. Row HTML uses the existing `JobFilaments`, `RankJobPrinters`, and `assignmentLabel`.

A load error keeps the previous rows when a previous view exists, and sets the server banner to that one error line. When no view has succeeded, the view is the banner and no table. Banner copy is the same early-return text the queue page uses today (`Failed to load print jobs: `, `Failed to load printers: `, `Failed to load printer slots: `, `Failed to load materials: `, `Failed to load material variants: `).

A successful load with `plan.Err` non-empty shows that plan error as the server banner and still shows the table. A successful load with an empty `plan.Err` has no server banner.

## When the view rebuilds

- A coalesced entity signal.
- `PlanCache.Publish`. The listener is invoked after `PlanCache`'s mutex is released, with a clone of the stored plan. The listener does a non-blocking send on a buffer of one. The hub goroutine does the REST read. The listener does not call `Poll`, `Enable`, `Disable`, or `Prioritize`. The cache field on `Scheduler` is unexported, so `Scheduler.SetPlanListener` installs that listener. `main` installs it before `scheduler.Run` starts.
- A new socket, when the hub has no successful view yet. That connect performs one refetch and then sends the snapshot.

A poll that does not publish does not rebuild the view.

## Diff

`Diff(previous, next)` compares two views. Each view has the server banner text, `smartQueueOn`, whether the low-priority divider is present, whether the table is absent, and the ordered rows (`id`, `section`, `html`).

It returns one `snapshot` when `previous` is nil or when the banner text, `smartQueueOn`, the divider, or emptiness differs.

Otherwise it returns `remove` for ids that disappeared, then `upsert` for rows whose `html`, `section`, or `before` changed. Upserts are in reverse display order. `before` is the id of the next row in the new order, or `""` when the row is last in its section.

`html` for a snapshot is the outer HTML of `<div id="queue-live">`. `html` for an upsert is the outer HTML of `<tr id="job-{id}">`. The switch form is inside the snapshot, with the same confirm text and the hidden `enabled` value it has today.

## Hub

Package `internal/web`. The WebSocket library is `github.com/coder/websocket`.

`GET /live` checks `page` before upgrading. Each accepted socket gets the current snapshot, then later frames. Two sockets both receive a later `remove`. After accept, the connection's read and write deadlines are cleared so the server's 15s `WriteTimeout` does not close the socket. The hub sends a ping every 30 seconds.

`POST` handlers return without waiting for a frame. Enable, disable, prioritize, and half-life publish a plan, and that publish wakes the hub. A successful cancel calls `Hub.Refresh` after `CancelPrintJob` returns nil, so the row disappears without waiting for MQTT.

## Page script

`internal/web/templates/live.js`, served with the page.

The socket URL is `ws://` or `wss://` plus `location.host` plus `/live?page=queue`, using `wss` when the page is `https`.

These functions are what the tests call:

- `liveApplySnapshot(html)`
- `liveApplyUpsert(msg)`
- `liveApplyRemove(id)`
- `liveSetActionError(text)` with `""` clearing it
- `liveScheduleDelay(attempt)` returning `1000`, `2000`, `4000`, then `15000`
- `liveOnVisible()`
- `liveStatus()` returning `Connecting…`, `Live`, or `Reconnecting…`

`submit` is handled on `document`. `fetch` sends the form body and `X-Buddy-Inline: 1`. A `422` body becomes the action error. A `204` clears it. A half-life `204` sets `#half-life-input` to the trimmed submitted text, which is the value `SetHalfLife` stores. The table changes only when a frame arrives.

`liveApplySnapshot` copies a sticky action error back into `#queue-live` when the new HTML has no `.error`. When the new HTML has `.error`, the action error is cleared. `#half-life-input` is not inside the replaced node.
