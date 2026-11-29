# Architecture

`printago.Store` wraps a REST `Client` and is the `ClientInterface` for the web server, the smart queue scheduler, and the filament tagger. The realtime session dials MQTT and pushes entity messages into the store. The store notifies the hub after applied messages and after a refresh.

## Session

`internal/realtime` keeps the current broker URL, client id, clean session, QoS 0 subscriptions, auto-reconnect, and 5-second connect retry.

`BrokerTLSConfig()` returns `&tls.Config{InsecureSkipVerify: true}`. `clientOptions` uses it. REST does not.

On connect, after subscribe, the session calls `Store.Connected`. On connection loss it calls `Store.ConnectionLost`. An entity message calls `Store.Enqueue(topic, payload)`. Printer-stats messages stay in the session map and are not enqueued. `entities/parts` stays ignored. The session does not call `Invalidate` and does not call `Hub.Refresh`.

## Envelope

A body is an object:

- `action`: `INSERT`, `UPDATE`, or `DELETE`
- `entityType`: the collection name
- `storeId`: ignored
- `entities`: map of id to a JSON object
- `changes`: map of id to a map of field name to `{"old": ..., "new": ...}`

`changes` is present on UPDATE. INSERT messages in the capture had `changes` as an empty object.

The topic suffix selects the collection, and `entityType` must equal that suffix:

| Topic suffix | Collection | Decode into |
|---|---|---|
| `print_jobs` | print jobs | `PrintJob` |
| `printers` | printers | `Printer` |
| `printer_slots` | printer slots | `PrinterSlot` |
| `materials` | materials | `Material` |
| `material_variants` | material variants | `MaterialVariant` |
| `part_material_assignments` | part assignments | `PartMaterialAssignment` |

## Apply

One loop owns the queue. It waits while apply is paused or the queue is empty. `Enqueue` appends under the store mutex.

- INSERT or UPDATE: for each id in `entities`, replace that id. For a print job, when the object has no `partBuild` key, copy `partBuild` from the previously stored job. A present `partBuild`, including null, replaces it. The same absent-key rule applies to `buildThumbnailUri` and `thumbnailUri`.
- UPDATE ids that are in `changes` and not in `entities`: when the id is already stored, set each field from `new` by merging onto the stored JSON and decoding again. Then apply the same absent-key rule for `partBuild`, `buildThumbnailUri`, and `thumbnailUri` when that field was not one of the changed fields. An id that is not stored is skipped.
- DELETE: remove the ids in `entities`. When `entities` is empty, remove the ids in `changes`.
- A part assignment with an empty `partId` is not stored.
- A dropped message does not change rows or clocks.
- An apply that changes at least one row sets that collection's `mqttAt` to `now`.

`GetPartMaterialAssignments(partID)` returns the stored assignments whose `partId` equals `partID`.

## Snapshot and reconnect

Apply starts paused. `ConnectionLost` pauses apply and increments a generation. `Connected`:

1. Pauses apply and increments the generation.
2. Reads printers, slots, materials, variants, and print jobs from the inner client, outside the lock.
3. Reads part assignments for every distinct part id on that print-job result. When the print-job read fails, it uses the part ids already stored.
4. Under the lock, when the generation changed, it returns without unpausing.
5. Otherwise it writes each successful collection with the merge below, bumps the snapshot epoch, sets `paused` false, and lets the loop drain the buffer. When the buffer is empty, that commit calls `OnChange` once.

The buffer from before and during the snapshot applies after the snapshot, in arrival order. When the buffer is not empty, `Connected` does not call `OnChange`. The apply loop calls it after the burst has been idle.

The smart queue scheduler is not paused. Store settings, group matching, matching troubleshoot, and `RunQueue` call the inner client directly.

## REST merge

Used by the snapshot and by background refresh.

Print jobs:

- Remember job ids applied from MQTT since the fetch started (`touched`).
- A REST job whose id is not in `touched` replaces the stored job.
- A REST job whose id is in `touched` copies `partBuild`, `buildThumbnailUri`, and `thumbnailUri` onto the stored job and leaves the other fields.
- A stored job that is absent from the REST result and absent from `touched` is removed.
- Success sets `restAt` and `partBuildAt`.

Other collections:

- When `touched` for that collection is empty, the REST list replaces the collection.
- When `touched` is not empty, the REST list is discarded and the MQTT rows stay.
- Success sets `restAt` either way.
- Part assignments succeed only when every requested part id succeeds. Any failure keeps the previous assignment map and does not move `restAt`. On success the map becomes the assignments returned for those part ids, keyed by assignment id.

A failed collection read keeps the previous rows and the previous timestamps. The first failure is remembered for the getter error.

## Refresh and stale text

`main` calls `Run` with the same context it passes to the scheduler. `Run(ctx)` starts three loops:

- Every 1 minute: refresh printers, slots, print jobs, and part assignments.
- Every 5 minutes: refresh materials and variants.
- Every 1 second: when `DataStatusText()` differs from the last announced text, call `OnChange`.

The snapshot is the first fill. The loops do not refresh once before their first interval.

A refresh whose read started before the current generation, or before `Connected` commits that generation, does not write rows, clocks, or remembered load errors, and does not call `OnChange`. A refresh that starts after that commit merges as usual.

`DataStatusText()` is `""` until print jobs, printers, slots, materials, and variants have each succeeded once. After that it is `Data is stale` when any of these is true, and `""` otherwise:

- Printers, slots, or part assignments: the newer of `restAt` and `mqttAt` is more than 1 minute ago. A part-assignment clock that has never been set does not count.
- Materials or variants: the newer of `restAt` and `mqttAt` is more than 5 minutes ago.
- `partBuildAt` is set and is more than 1 minute ago.

`now` is injectable. Production uses `time.Now`.

After the apply loop has been idle for 200 milliseconds, and after a successful refresh, the store calls `OnChange`. That idle coalesce is how a non-empty snapshot buffer notifies. A committed `Connected` calls `OnChange` itself when the buffer is empty. Tests set that idle wait with `SetIdleWait`. `main` sets `OnChange` to `Hub.Refresh`. A failed refresh does not call `OnChange` by itself. The 1-second loop does, when the text changes.

## Reads and cancel

Getters return copies. Mutating a returned job, its `PartBuild`, its maps, or a slice element does not change the store.

When a gating collection has never succeeded, its getter returns the last REST error, or the not-loaded error from `index.md` when no attempt has finished.

`CancelPrintJob` calls the inner client. When that returns nil, the store removes that job id. A non-nil error leaves the job in place. `partBuildAt` is unchanged.

`UpdatePrinterTags`, `UpdatePrintJobTags`, `PrioritizePrintJob`, `GetStoreSettings`, `UpdateStoreSettings`, `GroupMatching`, `MatchingTroubleshoot`, and `RunQueue` forward to the inner client and do not change the store.

## Page

`ClientInterface` does not gain a status method. `Server.SetDataStatus(fn func() string)` stores the function the page and the hub call. A nil function yields an empty string. `main` sets it to `store.DataStatusText`.

`queuePageData` gains `DataStatus string`. The template prints it as the text of `#data-status`.

`LiveMessage` for type `data-status` marshals `type` and `text`, and `text` is present when empty.

`liveApplyDataStatus(text)` sets `#data-status` to `text` or to empty when `text` is missing. `onmessage` calls it for `data-status`.

`Hub.serve` enqueues the `snapshot`, then a `data-status` frame with the current text. `Hub.Refresh` sends a `data-status` frame when the text changed. A text-only change does not send `snapshot`, `upsert`, or `remove`.
