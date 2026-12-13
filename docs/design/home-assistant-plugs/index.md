# Home Assistant plugs

The printer page turns a printer's mains plug on or off. Each plug is a Home Assistant `switch` whose entity id is derived from the printer name. Buddy keeps one WebSocket to Home Assistant. The smart queue does not read or change power.

`user-flows.md` is the behaviour contract. If another file in this directory disagrees with it, `user-flows.md` wins and the other file is updated to match.

## Implementation status

**Status:** complete
**Review fixes:** `6c14cb7`, `c6df747`

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees, in order |
| [public-surface.md](public-surface.md) | `POST /printers/power` and the plug markup on `GET /printers` |
| [architecture.md](architecture.md) | WebSocket session, cache, errors, and how the page reads them |
| [testing-strategy.md](testing-strategy.md) | Which test covers which flow |
| [tasks.md](tasks.md) | Batches, files, acceptance, verify commands |

## Problem

Printers sit on smart plugs that Home Assistant already controls. The operator has to leave the printer page to switch a plug. Buddy should show that plug on the printer card. Turning on sends `turn_on` immediately. Turning off sends `turn_off` after a confirmation.

The page already posts printer actions to buddy and renders cards from `printago.Store`. Home Assistant is a second system. The Docker service has a 64MB memory limit, so buddy cannot keep Home Assistant's full state list.

## Decisions

1. **Manual switches only.** A click sends one `switch.turn_on` or `switch.turn_off`. The smart queue, printer tags, and matching settings stay as they are.
2. **Only turning off confirms.** The browser asks `Turn off {name}?` before that post. Cancel sends nothing. This includes a printer that is Printing, Sending, or Paused. Turning on posts immediately.
3. **The name is the mapping.** `A01-P1S` controls `switch.a01_p1s_plug`. There is no mapping file and no mapping screen.
4. **One WebSocket.** Buddy dials Home Assistant, authenticates with a long-lived token, loads states, and subscribes to `state_changed`. The printer page never calls Home Assistant itself.
5. **Grey means "do not toggle".** A missing entity, a state other than `on` or `off`, an empty slug, a first connection still in progress, and a dropped socket all render a disabled grey plug. Only a dropped socket, or a first attempt that has failed, shows the disappearing error.
6. **A bad Home Assistant setup does not stop the daemon.** An empty URL or token leaves the feature off. A URL that never connects leaves the plugs grey and the rest of buddy running.
7. **`connecting` is a third `data-ha` value.** The first attempt has not failed yet, so the page must not toast `Home Assistant unreachable` during a normal startup.

## Assumptions

- The toast stays up for 3000ms. A newer toast replaces the text and restarts that timer. Reconnecting does not hide it early. A later snapshot that is still `down` does not start a second toast.
- `#ha-error` sits in `.page-status`, after `#data-status`. That block is already the top-right of the page head.
- Plug colours are `#16a34a` on, `#2563eb` off, and `#94a3b8` unavailable. The icon is a 16×16 inline SVG using `currentColor`. The accessible name is the button's `aria-label`.
- The button is in `.printer-head`, immediately before the ready checkbox. It is not copied into the detail panel.
- Reconnect waits 1s, then 2s, 4s, 8s, 16s, then 30s, and stays at 30s. A successful `auth_ok` resets the sequence.
- Dial, ping, and the power post each use a 10s deadline.
- The session pings every 30s. Any received message postpones the next ping. A ping with no result within 10s is a drop.
- The cache keeps at most 256 entities matching `^switch\.[a-z0-9_]+_plug$`. Extra entities from `get_states` are ignored in array order.
- The command queue holds 8 calls. A full queue returns `busy`.
- `http` becomes `ws` and `https` becomes `wss`. A trailing slash is removed. Any existing path is kept and `/api/websocket` is appended. The query string is dropped.
- Whitespace around the URL and the token is trimmed. A value that becomes empty disables the feature. `Load` does not validate the URL.
- An event applies only when its `last_updated` is strictly after the cached Home Assistant time. Equal times keep the cache. A missing `last_updated` still applies and stores the local time. A null `new_state` removes the entity. A `state_changed` with no `state` is ignored.
- A successful service call writes the requested `on` or `off` into the cache before it returns, and does not move the stored Home Assistant time.
- `docker-compose.yml` already loads `.env`. It does not need a new variable line.
- The web UI still has no login. Anyone who can open the port can post power, the same as the chamber light.

## Non-goals

- The smart queue does not skip a printer whose plug is off, and it does not turn plugs on or off.
- No mapping file, mapping screen, or per-printer override.
- No plug control on the queue page or in the printer detail panel.
- No control of lights, scripts, or entities that are not `switch.*_plug`.
- No persistent `.error` banner for an inline power failure.
- No process exit when Home Assistant is missing, slow, or rejecting the token.
- The saved Printago OpenAPI file is not edited.
- `docker-compose.yml` resource limits stay as they are.

## Batches

1. **Home Assistant connection** — optional env, entity ids, the WebSocket session, cache, ping, reconnect, and `turn_on` / `turn_off`. No printer-page change.
2. **Printer page** — plug buttons, `POST /printers/power`, the toast, live refresh, process wiring, and operator docs.

## Production checks

### 1. Graceful shutdown

The session runs on the same context `main` cancels for `SIGINT` and `SIGTERM`. Cancel closes the socket and `Run` returns. It does not wait for Home Assistant. Pending power commands receive `ErrUnreachable`. Dial, ping, and `POST /printers/power` each use a 10s deadline. Process exit stays the existing cron drain. The session must not block that exit.

### 2. Eventual consistency

The operator who just confirmed a power change reads it back: `Set` writes the requested state into the cache before it returns, and the handler then refreshes the printers view. A `state_changed` whose `last_updated` is after the cached Home Assistant time overwrites that value. An older or equal time does not.

A missing entity is an empty cache lookup (`plug not found`). A stored state other than `on` or `off` is `plug unavailable`. A down socket clears the cache, so the page does not keep showing green or blue. Two posts for one plug both run, in queue order. `turn_on` and `turn_off` are idempotent for the same entity and direction. The last acknowledged call is what the cache shows until a newer Home Assistant event arrives.

A stale cache must not report success for a plug Home Assistant has removed. `Set` returns `ErrNotFound` or `ErrUnavailable` without a service call when the cache has no `on` or `off` value. Success is returned only after a successful `call_service` result.

### 3. Caching

The cost is the printer view. MQTT rebuilds that view often, and the view must not dial Home Assistant on each rebuild. The 64MB container also cannot retain a full `get_states` payload.

Stale `on` or `off` is acceptable only while `data-ha` is `up`, until the next applied event or the next successful `Set`. The operator acts on the colour, so a down socket clears the cache and the icons go grey. `connecting` is also grey.

The map holds at most 256 `switch.*_plug` entries and drops all of them on disconnect. One process talks to one Home Assistant, so the map is not keyed by tenant. The raw `get_states` message is discarded after the filter.

### 4. Concurrency

One goroutine owns socket reads and writes. Power calls are lightweight tasks on a buffered channel of 8. The cache lock covers the map read or replace only. It is not held across a socket read, a socket write, or `OnChange`. `OnChange` runs in its own goroutine. `turn_on` and `turn_off` are naturally idempotent per entity id and direction. A repeated post sends the same service again.

### 5. Dependency boundaries

The printer page depends on `homeassistant.Plugs`. `main` constructs `*homeassistant.Session`. Web tests pass a fake. Session tests dial an `httptest` WebSocket server through an injected dial function. The concrete session stays out of the page tests.
