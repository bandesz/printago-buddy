# MQTT store

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on refresh intervals and stale-data warnings throughout this design.

Buddy keeps one in-memory store of the Printago collections it reads. MQTT entity messages update that store. REST fills it on connect and refreshes it in the background. A failed refresh keeps the last good copy. When that copy is older than its interval, `/queue` shows `Data is stale`.

`user-flows.md` is the behaviour contract. If another file in this directory disagrees with it, `user-flows.md` wins and the other file is updated.

This design supersedes the live-updates decisions that entity messages only refetch REST and that `CachingClient.Invalidate` runs before that refetch. Completed live-updates flows for the socket, the forms, and the row diff stay in force. Where this directory and `docs/design/live-updates/` disagree about entity messages, cache invalidation, or `#data-status`, this directory wins.

## Implementation status
**Status:** complete
**Review fixes:** `b23f452`

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees on `/queue` |
| [public-surface.md](public-surface.md) | `#data-status` and the `data-status` socket frame |
| [architecture.md](architecture.md) | Store, apply, snapshot, refresh, session wiring |
| [error-handling.md](error-handling.md) | Failed reads, dropped messages, a down broker |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

Entity MQTT messages already carry the changed rows, and the session throws those bodies away and refetches over REST. `Invalidate` drops a good cached copy before that refetch. A failed refetch then has nothing to show. The broker certificate for `realtime.printago.io` expired on 7 Aug 2025, so a verified TLS dial does not connect.

## Decisions

1. **One store.** `printago.Store` is the `ClientInterface` passed to the web server, the smart queue scheduler, and the filament tagger. It wraps the REST `Client`.
2. **Pause, buffer, snapshot, apply.** On process start and on every MQTT connection loss, apply pauses, the session connects and buffers, REST writes the snapshot, then the buffer is applied in arrival order.
3. **Full `entities` win.** An INSERT or UPDATE replaces each id in `entities`. `changes` is `{field: {old, new}}` and is applied only for an id that is absent from `entities`.
4. **`partBuild` stays when the key is absent.** A print-job MQTT object without `partBuild` keeps the stored `partBuild`. The same absent-key rule applies to `buildThumbnailUri` and `thumbnailUri`, so the preview stays until the next successful print-job REST read.
5. **Refresh never clears a failure.** A background REST refresh replaces a collection only after that call succeeds. A failure keeps the previous rows and the previous timestamps.
6. **Stale is a separate line.** `#data-status` is outside `#queue-live`. The text is empty or `Data is stale`. The load-error banner stays the banner for a collection that has never loaded.
7. **MQTT TLS verification is off.** The session dials with `InsecureSkipVerify: true` until Printago renews the certificate. REST keeps normal TLS verification. There is no environment flag.
8. **The smart queue scheduler keeps running.** It is not the internal MQTT queue. Cancel still removes the job from the store when Printago accepts the cancel.

## Assumptions

- `storeId` inside an entity message is ignored. The subscription already selects the store.
- A DELETE with a non-empty `entities` map removes those ids. A DELETE with an empty `entities` map removes the ids in `changes`.
- Apply order is the order in which handlers take the store lock. The last applied message for an id wins. There is no `updatedAt` comparison.
- An unknown `action`, a mismatched `entityType`, or a JSON body that is not the envelope is dropped. The stored rows and clocks stay.
- Zero-value decoding replaces a stored row for every field except print-job `partBuild`, `buildThumbnailUri`, and `thumbnailUri` when that key is absent. A present value, including null, replaces the stored value.
- Part-assignment documents decode as `PartMaterialAssignment` and are stored by assignment `id`. A document with an empty `partId` is dropped.
- Getter errors before the first attempt are `print jobs not loaded`, `printers not loaded`, `printer slots not loaded`, `materials not loaded`, and `material variants not loaded`. After a failed first attempt, the getter returns that REST error.
- `GetPartMaterialAssignments` for an unknown part returns an empty slice and a nil error.
- Stale means `now` minus the newest success is **greater than** the interval. An age equal to the interval is not stale.
- `#data-status` is empty until print jobs, printers, slots, materials, and variants have each succeeded once.
- The part-assignment clock and the `partBuild` clock count toward stale only after their own first success.
- Short refresh and the short stale interval are 1 minute. Long refresh and the long stale interval are 5 minutes. The status check is every 1 second. Tests may inject shorter intervals and a clock.
- The apply-idle coalesce before `OnChange` is 200 milliseconds. A committed `Connected` with an empty buffer calls `OnChange` once without waiting. A non-empty buffer still waits for that coalesce.
- A connection generation that changes during a snapshot discards that snapshot. A refresh that started before that commit, or before the current generation, does not write. The later `Connected` call is the one allowed to unpause.
- Background refresh of part assignments succeeds only when every current job part id succeeds.
- Messages are not logged with their bodies.
- `AGENTS.md` is updated in the last task to describe the store, the stale line, and the skipped MQTT certificate check.

## Non-goals

- No TLS skip on REST, and no environment flag for the MQTT certificate.
- No pause of the smart queue scheduler, and no change to assignment, reservations, half-life, or `QUEUE_POLL_INTERVAL`.
- No rendering of printer stats, and no subscription to `entities/parts`.
- Store settings, group matching, matching troubleshoot, and `RunQueue` stay direct REST calls.
- No login, and no edit of `docs/printago-api-swagger.json`.
- The completed live-updates socket, form, and row-diff behaviour stays.

## Public surface

`#data-status` on `GET /queue`, and a `data-status` frame on `GET /live?page=queue`. Contract: [public-surface.md](public-surface.md). Compatibility of both additions: **additive**.

## Batches

1. **Store and apply** — envelope, snapshot, buffer, getters, session wiring, queue row update.
2. **Background refresh** — in-place refresh, stale clock, removal of `CachingClient`.
3. **Stale line** — `#data-status`, the socket frame, `AGENTS.md`.
