# Architecture

`internal/homeassistant` owns the socket and the cache. `internal/web` renders and posts. `main` starts the session only when both environment variables are non-empty after trim.

## Names

`EntityID(name)` returns `switch.` + slug + `_plug`, or `""` when the slug is empty.

| Name | Entity id |
|---|---|
| `A01-P1S` | `switch.a01_p1s_plug` |
| `A01 P1S` | `switch.a01_p1s_plug` |
| `A01--P1S` | `switch.a01_p1s_plug` |
| `  A01-P1S  ` | `switch.a01_p1s_plug` |
| `Ä01` | `switch.01_plug` |
| `""` or `---` | `""` |

`WebSocketURL` maps the configured base URL:

| Base | Socket |
|---|---|
| `http://ha.local:8123` | `ws://ha.local:8123/api/websocket` |
| `https://ha.local:8123/` | `wss://ha.local:8123/api/websocket` |
| `http://ha.local:8123/prefix` | `ws://ha.local:8123/prefix/api/websocket` |

An empty string, a missing host, or a scheme other than `http` or `https` returns an error. `Run` logs that error, stays `down`, and retries on the reconnect delays. It does not exit the process.

## Session

`Plugs` is the page's boundary:

```go
type Plugs interface {
    Status() string
    State(entityID string) string
    Set(ctx context.Context, entityID string, on bool) error
}
```

`Status` is `connecting`, `up`, or `down`. `State` is `on`, `off`, or `""`. `""` means the entity is not in the cache.

`*Session` also has `SetOnChange(func())`, `SetReconnectDelays([]time.Duration)`, `SetPingInterval(time.Duration)`, and `SetPingTimeout(time.Duration)`. `New(url, token)` starts in `connecting` with delays `1s, 2s, 4s, 8s, 16s, 30s`, a 30s ping, and a 10s ping timeout. `Run(ctx)` returns nil when `ctx` is cancelled.

One goroutine reads the socket and is the only writer. `Set` sends a task on a channel of 8. The cache mutex covers the map only.

Connection sequence after a successful dial:

1. Read `auth_required`.
2. Send `{"type":"auth","access_token":"<token>"}`. The token is not logged.
3. `auth_invalid` closes the socket and becomes `down`.
4. Send `get_states`.
5. Keep entities whose `entity_id` matches `^switch\.[a-z0-9_]+_plug$`, at most 256, in array order. Store `on`, `off`, or `unavailable` for any other state. Record `last_updated`.
6. Send `subscribe_events` for `state_changed`.
7. When that result is successful, set `up` and call `OnChange`.

Until step 7 of the first attempt, status stays `connecting`. Any failure of that first attempt, and any later drop, sets `down`, clears the map, and calls `OnChange`. Later retries stay `down` until step 7 succeeds. A success resets the reconnect delay.

`state_changed` for a non-matching entity is ignored. A null `new_state` deletes the id. Otherwise the event applies only when `last_updated` is strictly after the cached time.

Every 30s without an inbound message, the loop sends `{"id":n,"type":"ping"}`. No result within 10s is a drop.

Dial uses a 10s timeout derived from `Run`'s context. Cancel closes the socket so a blocked read returns. Commands still in the channel get `ErrUnreachable`.

```go
var (
    ErrUnreachable = errors.New("unreachable")
    ErrNotFound    = errors.New("not found")
    ErrUnavailable = errors.New("unavailable")
)
```

`Set` while status is not `up` returns `ErrUnreachable` and does not write to the socket. A missing cache entry returns `ErrNotFound`. A cached value other than `on` or `off` returns `ErrUnavailable`. A full channel returns `errors.New("busy")`. Otherwise the loop sends:

```json
{"id":1,"type":"call_service","domain":"switch","service":"turn_on","target":{"entity_id":"switch.a01_p1s_plug"}}
```

`turn_off` is the same with `"service":"turn_off"`. The call uses the caller's context, which the handler limits to 10s. A failed result returns `error.message`. On success the loop stores the requested `on` or `off` without moving `last_updated`, releases the lock, calls `OnChange`, and returns nil.

`OnChange` is invoked in a new goroutine, and never while the cache lock is held. Ignored events do not notify.

Command ids start at 1 for each connection and increase by 1. `auth` has no id. A missing `last_updated` still applies the event and stores `time.Now()` as its Home Assistant time. A `state_changed` with no `state` is ignored.

The session accepts these payloads:

```json
{"type":"auth_required","ha_version":"2026.12.0"}
{"type":"auth_ok","ha_version":"2026.12.0"}
{"type":"auth_invalid","message":"invalid_token"}
{"id":1,"type":"result","success":true,"result":[{"entity_id":"switch.a01_p1s_plug","state":"on","last_updated":"2026-12-12T12:00:00.000000+00:00"}]}
{"id":2,"type":"result","success":true}
{"id":3,"type":"event","event":{"event_type":"state_changed","data":{"entity_id":"switch.a01_p1s_plug","new_state":{"state":"off","last_updated":"2026-12-12T12:00:01.000000+00:00"}}}}
{"id":4,"type":"result","success":false,"error":{"code":"not_found","message":"nope"}}
```

`new_state: null` removes that `entity_id`. Extra fields are ignored.

## Page

`Server.SetPlugs` stores the interface. A nil plugs value means the feature is off.

`BuildPrintersView` asks `Status` and `State` while it builds cards. It does not call `Set`. MQTT refreshes keep using the cache.

| Status | `data-ha` | Button |
|---|---|---|
| nil plugs | attribute absent | omitted |
| `connecting` | `connecting` | unavailable |
| `down` | `down` | unavailable |
| `up` and state `on` or `off` | `up` | that colour |
| `up` and `State` is `""` | `up` | unavailable |

`printersLiveView` records the `data-ha` value parsed from the snapshot. `printersDiff` sends a snapshot when that value changes, the same way a banner change does.

`main` calls `SetPlugs` and `SetOnChange(func() { hub.Refresh(schedCtx) })` before `Run`. The handler also calls `refreshPrinters` after a 204, which matches the other printer posts. Both refreshes are allowed.

The power handler does not use `finishPrinterPost`'s prefix. It maps sentinels to the strings in `public-surface.md`, then calls `redirectPrinters` and, on success, `refreshPrinters`.

`live.js` treats a form whose action path is `/printers/power` separately. A 422 shows `#ha-error` and does not call `liveSetActionError`. A 204 does not clear `liveActionError`. Other forms keep today's banner behaviour.

## Error handling

| Condition | Operator sees | Session |
|---|---|---|
| First dial still running | Grey plugs, no toast | `connecting` |
| Dial, auth, `get_states`, subscribe, read, or ping fails | Flow 4 | cache cleared, `down`, retry |
| `auth_invalid` | Flow 4 | same retry, process stays up |
| Inline power error | `#ha-error` for 3000ms, previous colour | no cache write |
| Successful `Set` | Button matches the new state on the next view | cache updated before return |
| Feature off | Flow 6 | `Run` is not started |
