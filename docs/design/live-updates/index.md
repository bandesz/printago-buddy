# Live updates

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on REST refetches on entity changes and queue rendering throughout this design.

The queue page stops reloading itself. Buddy keeps one MQTT session to Printago, refetches over REST when an entity changes, and pushes HTML fragments to the browser over a WebSocket.

`user-flows.md` is the behaviour contract. If another file disagrees with it, this index and `user-flows.md` win, then the other file is updated to match.

## Implementation status
**Status:** complete
**Review fixes:** `a6545b7`, `b71b90b`, `7d43111`, `efbdae0`

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees on `/queue` |
| [public-surface.md](public-surface.md) | `GET /queue`, `GET /live`, and the four queue posts |
| [architecture.md](architecture.md) | MQTT session, refetch, fragment diff, hub |
| [error-handling.md](error-handling.md) | Banners, dropped frames, and a down broker |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

`/queue` reloads the whole document every 10 seconds. A reload throws away an unsaved half-life value, and it stops while the iPad has Safari in the background. Printago already publishes printer stats and entity changes on MQTT. The page should update from that stream, through Buddy, while the operator is looking at it, and paint the current queue when the socket comes back.

## Decisions

1. **MQTT stays in the daemon.** The browser opens a WebSocket to Buddy only. It never sees the API key or the broker URL.
2. **Entity messages refetch REST.** Their bodies are not decoded as jobs, printers, or slots. `printer-stats` messages are stored and are not drawn on `/queue`.
3. **HTML fragments.** The socket sends a `snapshot` of `#queue-live`, then `upsert` and `remove` for one row. Go templates are the only renderer.
4. **The smart queue poll stays.** It still matches, reserves, and runs jobs on `QUEUE_POLL_INTERVAL`. A published plan re-renders the queue. The poll is not replaced by MQTT.
5. **Scripted posts do not navigate.** With `X-Buddy-Inline: 1`, success is `204` and a rejection is `422` with the same message the redirect used. Without the header, the `303` redirect stays.
6. **`#smart-queue-toggle` lives inside `#queue-live`.** A snapshot then updates the switch and the table together. `#half-life-input` and `#live-status` stay outside that element, so a snapshot does not wipe an unsaved half-life. This placement is what makes Flows 5 and 6 happen through the snapshot the public surface already sends.
7. **A `?error=` query is first paint only.** The first `snapshot` replaces `#queue-live`. When that snapshot has no server banner, the query text goes away. It is not an action error.

## Assumptions

- Broker URL is `mqtts://realtime.printago.io:8883`. Username is `PRINTAGO_STORE_ID`. Password is `PRINTAGO_API_KEY` with no `ApiKey ` prefix.
- The client id is `apiclient_` + the first 24 characters of the API key + `_` + 8 hex characters. The suffix is generated once per process and reused on reconnect. A key shorter than 24 characters uses the whole key as the middle part.
- Subscriptions are QoS 0, clean session. Entity topics are exact. Printer stats use the `#` wildcard.
- The coalesce window is 200ms. Tests may inject a shorter window.
- Connect retry interval is 5 seconds. A broker failure does not exit the process.
- The hub ping interval is 30 seconds.
- Browser reconnect delays are 1s, 2s, 4s, then 15s. A visible document or a `pageshow` connects immediately when the socket is not open, and the delay resets to 1s after an open.
- The script listens for `submit` on `document`, so a replaced form still posts. It ignores a second submit from the same form while that form's fetch is in flight.
- A `snapshot` or `upsert` whose `before` id is missing inserts the row as if `before` were `""`.
- A JSON frame the script cannot parse is ignored and the socket stays open.
- Expired printer stats stay stored until a newer message for that printer arrives.
- A missed entity event is repaired by a later event, or by the cache TTL on the next read. Job rows also refresh when a plan publish refetches `GetPrintJobs`.
- The daemon still has no login.
- `SetHalfLife` stores the trimmed submitted text. A half-life `204` sets `#half-life-input` to that text.

## Non-goals

- This design does not add the `/printers` page. `page=printers` is specified by [printers-page](../printers-page/).
- No browser MQTT client and no slicer-progress subscription.
- No change to smart queue assignment, reservations, half-life meaning, or poll interval.
- No document reload when the iPad resumes. Resume is the socket reconnect in Flow 8.
- The filament tagger stays on its cron.
- The saved OpenAPI file is not edited.
- Printer-stats are not rendered.

## Batches

1. **Realtime refresh** — MQTT session, message classify, cache invalidate, coalesced refetch.
2. **Live hub** — fragment diff, queue view, plan listener, `GET /live`.
3. **Queue page** — markup, inline posts, browser script, README and AGENTS.md.
