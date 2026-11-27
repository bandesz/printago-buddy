# Error handling

## REST load

The view builder uses one banner line and stops, in this order:

| Failure | Banner | Table |
|---|---|---|
| `GetPrintJobs` | `Failed to load print jobs: ` + cause | none, until a later success |
| `GetPrinters` | `Failed to load printers: ` + cause | none |
| `GetPrinterSlots` | `Failed to load printer slots: ` + cause | none |
| `GetMaterials` | `Failed to load materials: ` + cause | none |
| `GetMaterialVariants` | `Failed to load material variants: ` + cause | none |

When a previous successful view exists, that failure replaces the server banner and keeps the previous rows. `GET /queue` on a cold failure still returns `200` with the banner and no table, as it does today.

A part-assignment error is logged. That job's filament list is empty. There is no banner line.

`plan.Err` is the server banner only when the REST reads succeeded. The table stays. Assignments stay on the last plan whose reservations were fully written, which is the plan `Publish` already stored.

## Action errors

A `422` body is the action error. Row `upsert` and `remove` frames do not remove it. A `snapshot` whose HTML contains `.error` replaces it. A `snapshot` whose HTML has no `.error` leaves it in place. A later `204` clears it.

`400` `bad request` and `405` `method not allowed` stay as they are. The script does not treat them as the banner.

## MQTT

| Event | Result |
|---|---|
| Dial or broker drop | Logged. `Run` retries every 5 seconds until ctx cancel. The process stays up. Open sockets keep the last fragments. |
| Empty payload, invalid JSON, or printer-stats without `printerId` | Logged and dropped. The previous stat for that printer stays. |
| Entity topic outside the six names | Ignored. No refetch. |
| Missed entity event | The next event refetches. Until then, cached printers, slots, materials, variants, and part assignments expire on their existing TTL. Job rows refresh on the next `PlanCache.Publish` because `GetPrintJobs` is uncached. |

A key that cannot read a topic receives no messages for it. The REST poll still publishes plans.

## Socket

A client disconnect or a failed write drops that client. Other clients stay subscribed. The next connect for that browser sends a fresh `snapshot`.

A text frame from the browser is ignored.

The script ignores a JSON frame it cannot parse and leaves the socket open.
