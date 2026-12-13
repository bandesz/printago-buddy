# Tasks

Batches run in order. Tasks inside a batch run in order. `user-flows.md` wins if a task and a flow disagree; fix the task before implementing.

Domain skills: none. Session tests use `httptest` and `coder/websocket`. Page tests use `httptest` and goja.

No `printago.ClientInterface` method is added. The existing fakes stay as they are.

## Batch 1: Home Assistant connection

**Status:** done
**Scope:** Config, entity ids, and the WebSocket session. Excludes: printer markup, `POST /printers/power`, `live.js`, `main`.

### Task 1.1: Optional Home Assistant env

**Status:** done — `82cd7d1`

- Files: Modify `internal/config/config.go`, `internal/config/config_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/config/ -count=1 -run 'TestLoad_homeAssistant'`
- Acceptance:
  - `Load` with both variables unset returns a nil error, and `HomeAssistantURL` and `HomeAssistantToken` are empty
  - A URL of ` http://ha.local:8123 ` and a token of ` abc ` are stored as `http://ha.local:8123` and `abc`
  - Only the URL, and only the token, each leave the other field empty and still return a nil error
  - A missing `PRINTAGO_API_KEY` still returns an error
- Out of scope: Dialing, URL scheme checks

### Task 1.2: Entity id and socket URL

**Status:** done — `79470b6`

- Files: Create `internal/homeassistant/entity.go`, `internal/homeassistant/entity_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/homeassistant/ -count=1 -run 'TestEntityID|TestWebSocketURL'`
- Acceptance:
  - `EntityID("A01-P1S")`, `EntityID("A01 P1S")`, `EntityID("A01--P1S")`, and `EntityID("  A01-P1S  ")` each return `switch.a01_p1s_plug`
  - `EntityID("Ä01")` returns `switch.01_plug`
  - `EntityID("")` and `EntityID("---")` return `""`
  - `WebSocketURL("http://ha.local:8123")` returns `ws://ha.local:8123/api/websocket`
  - `WebSocketURL("https://ha.local:8123/")` returns `wss://ha.local:8123/api/websocket`
  - `WebSocketURL("http://ha.local:8123/prefix")` returns `ws://ha.local:8123/prefix/api/websocket`
  - `WebSocketURL("http://ha.local:8123?x=1")` returns `ws://ha.local:8123/api/websocket`
  - An empty string, `ftp://ha.local`, and `http://` each return an error
- Out of scope: The socket loop

### Task 1.3: Connect, authenticate, and load plugs

**Status:** done — `3e6b13d` (+ review fixes: `c202beb`)

- Files: Create `internal/homeassistant/session.go`, `internal/homeassistant/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/homeassistant/ -count=1 -run TestSessionConnect`
- Acceptance:
  - Before the first attempt finishes, `Status()` is `connecting`
  - A fake server that completes `auth_required`, `auth`, `get_states`, and `subscribe_events` makes `Status()` `up`
  - The auth message is `{"type":"auth","access_token":"<token>"}` and the test token is not written to the log
  - From states `switch.a01_p1s_plug=on`, `switch.other=off`, and `light.lamp=on`, `State("switch.a01_p1s_plug")` is `on` and `State("switch.other")` and `State("light.lamp")` are `""`
  - A Home Assistant state of `unavailable` makes `State` return `""`, the same as an id that was not in the result. Task 1.7 is what distinguishes them
  - The 257th matching entity in `get_states` is not stored
  - `OnChange` runs after status becomes `up`, and a dial that has not finished does not call `OnChange`
  - Canceling the `Run` context makes `Run` return nil
  - The dial context deadline is at most 10s
- Out of scope: `state_changed`, ping, reconnect delays, `call_service`

### Task 1.4: Apply state_changed

**Status:** done — `e931c99` (+ review fixes: `52ab381`)

- Files: Modify `internal/homeassistant/session.go`, `internal/homeassistant/session_test.go`
- TDD: yes
- UI flow: Flow 1 step 5
- Verify: `go test ./internal/homeassistant/ -count=1 -run TestSessionStateChanged`
- Acceptance:
  - An event with a later `last_updated` changes `State` from `on` to `off` and calls `OnChange`
  - An event with an equal or earlier `last_updated` leaves `on` in place and does not call `OnChange`
  - An event with no `last_updated` changes the state and calls `OnChange`
  - An event with no `state` leaves the cache unchanged and does not call `OnChange`
  - A null `new_state` removes the id, and `State` returns `""`
  - `light.lamp` and `switch.noplug` do not enter the cache
- Out of scope: `call_service`, the printer page

### Task 1.5: Ping timeout clears the cache

**Status:** done — `b621179`

- Files: Modify `internal/homeassistant/session.go`, `internal/homeassistant/session_test.go`
- TDD: yes
- UI flow: Flow 4
- Verify: `go test ./internal/homeassistant/ -count=1 -run TestSessionPing`
- Acceptance:
  - With `SetPingInterval` and `SetPingTimeout` shorter than the test, a silent socket receives `{"type":"ping"}`
  - No ping result within the configured timeout sets `Status()` to `down`, `State` of a previously `on` plug to `""`, and calls `OnChange`
  - `New` uses a 30s interval and a 10s timeout
  - Any inbound message postpones the next ping
- Out of scope: The reconnect delay sequence

### Task 1.6: Reconnect without exiting

**Status:** done — `6180d75`

- Files: Modify `internal/homeassistant/session.go`, `internal/homeassistant/session_test.go`
- TDD: yes
- UI flow: Flow 4 step 4
- Verify: `go test ./internal/homeassistant/ -count=1 -run TestSessionReconnect`
- Acceptance:
  - `auth_invalid` sets `down`, clears the cache, and `Run` keeps going
  - `SetReconnectDelays([]time.Duration{time.Millisecond})` dials a second time after that delay
  - A later successful auth sets `up` and the following failure waits the first delay again
  - A URL `WebSocketURL` rejects sets `down` and retries. `Run` returns only when its context is cancelled
- Out of scope: Printer markup

### Task 1.7: turn_on and turn_off

**Status:** done — `23aac4f`

- Files: Modify `internal/homeassistant/session.go`, `internal/homeassistant/session_test.go`
- TDD: yes
- UI flow: Flow 2, Flow 3, Flow 5
- Verify: `go test ./internal/homeassistant/ -count=1 -run TestSessionSet`
- Acceptance:
  - `Set(ctx, "switch.a01_p1s_plug", true)` while `up` and cached `off` sends `call_service` `switch.turn_on` with that `entity_id`, then `State` is `on` before `Set` returns
  - `Set(..., false)` sends `turn_off` and `State` is `off`
  - The stored `last_updated` does not change on that write
  - A following older `state_changed` does not overwrite it
  - Status `down` or `connecting` returns `ErrUnreachable` and sends no `call_service`
  - A missing id returns `ErrNotFound` and sends nothing
  - A cached `unavailable` returns `ErrUnavailable` and sends nothing
  - A full channel of 8 returns an error whose text is `busy`
  - A result `success: false` with `error.message` `nope` returns an error whose text is `nope` and leaves the previous state
  - A cancelled caller context returns before the fake server replies
- Out of scope: The HTTP route

## Batch 2: Printer page

**Status:** done
**Scope:** Plug buttons, the power route, the toast, process wiring, and operator docs. Excludes: smart queue behaviour.

### Task 2.1: Render the plug button

**Status:** done — `366bba2`

- Files: Modify `internal/web/templates/printers.html`, `internal/web/printers_handler.go`, `internal/web/live_hub.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 3 precondition, Flow 6, Flow 7
- Verify: `go test ./internal/web/ -count=1 -run TestPrinterPlugIcons`
- Acceptance:
  - With plugs `up`, printer `A01-P1S` whose state is `off` renders `#plug-{id}` before `#ready-{id}`, `class="plug-off"`, `data-state="off"`, `action="/printers/power"`, hidden `state=on`, and no confirm
  - State `on` renders `class="plug-on"`, `data-state="on"`, hidden `state=off`, and `confirm('Turn off A01-P1S?')`
  - A missing entity renders a disabled `data-state="unavailable"` button with `aria-label="No plug for A01-P1S"` and no `<form action="/printers/power">` around it
  - The button is outside `<template id="panel-{id}">` and contains the power SVG from `public-surface.md` (`width="20"` and `stroke="currentColor"`)
  - A name `A&B` does not appear as the raw substring `A&B` in the plug markup
  - `data-ha="up"` is on `#printers-live`. Status `connecting` renders `data-ha="connecting"` and every plug unavailable, with no toast markup filled in
  - Status `down` renders `data-ha="down"` and every plug unavailable
  - Nil plugs omit every `#plug-` id and omit `data-ha`. `#ready-{id}` is still present
  - An empty printer list still shows `No printers.` and sets `data-ha` to the session status when plugs are set
  - `#ha-error` is hidden, empty, inside `.page-status`, and outside `#printers-live`
  - `printersDiff` sends a snapshot when `data-ha` changes and the articles are unchanged
  - An article HTML change with the same `data-ha` still sends an upsert, and a banner change still sends a snapshot
- Out of scope: The POST handler, `live.js` timer
- Error paths: Flow 6 and the grey button ship here. Flow 5 ships in task 2.2

### Task 2.2: POST /printers/power

**Status:** done — `fae3abd`

- Files: Modify `internal/web/server.go`, `internal/web/printers_handler.go`, `internal/web/printers_page_test.go`
- TDD: yes
- UI flow: Flow 2, Flow 3, Flow 4 direct post, Flow 5, Flow 6 direct post
- Verify: `go test ./internal/web/ -count=1 -run TestPrinterPowerPost`
- Acceptance:
  - Inline `state=on` for a known printer whose plug is `off` returns 204, calls `Set` with `on` true and `switch.a01_p1s_plug`, and refreshes the printers view so the button is green
  - Inline `state=off` while the printer badge is Printing returns 204 and calls `Set` with `on` false
  - Inline `state=maybe` returns 422 `invalid power state` and does not call `Set`
  - Inline id `nope` returns 422 `invalid printer id`
  - A well formed unknown id returns 422 `Failed to set printer power: printer not found`
  - Nil plugs returns 422 `Home Assistant is not configured`
  - `Set` returning `ErrUnreachable`, `ErrNotFound`, `ErrUnavailable`, and `errors.New("busy")` return the four bodies in `public-surface.md`
  - `Set` returning `errors.New("nope")` returns 422 `Failed to set printer power: nope` and the button colour is unchanged
  - A full-page POST of `state=maybe` returns 303 to `/printers?error=invalid%20power%20state`
  - `GET` returns 405 `method not allowed`
  - The handler's `Set` context ends within 10s
- Out of scope: Confirm dialog, `#ha-error` timer
- Error paths: Flow 5's HTTP bodies and Flow 4's direct post ship here. The toast ships in task 2.3

### Task 2.3: Toast and confirm in the live script

**Status:** done — `1b2e5a9`

- Files: Modify `internal/web/templates/live.js`, `internal/web/live_script_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 2, Flow 3, Flow 4, Flow 5
- Verify: `go test ./internal/web/ -count=1 -run TestLiveScriptPrinterPower`
- Acceptance:
  - Submitting the off form is prevented when `confirm` returns false, and `fetch` is not called
  - When `confirm` returns true, the fetch URL path is `/printers/power`, the method is `POST`, and `X-Buddy-Inline` is `1`
  - Submitting the on form posts `state=on` without calling `confirm`
  - A 422 body `Failed to set printer power: nope` sets `#ha-error` to that text and does not add `.error` inside `#printers-live`
  - 3000ms later `#ha-error` is hidden and empty
  - A second 422 before the timer fires replaces the text and restarts the 3000ms timer
  - A 204 from `/printers/power` leaves an existing ready-toggle `.error` in place
  - A ready-toggle 422 still renders `.error` and does not show `#ha-error`
  - Script startup with `data-ha="down"` already on `#printers-live` shows `Home Assistant unreachable` in `#ha-error` without waiting for a snapshot
  - A later first snapshot of `data-ha="down"`, when startup saw `up` or `connecting`, shows that same toast
  - A following snapshot that is still `down` does not change that timer
  - A first snapshot of `data-ha="connecting"` or `data-ha="up"` does not show `#ha-error`
  - After `up`, a snapshot of `down` shows the unreachable toast again
- Out of scope: Session reconnect
- Error paths: Flow 4's toast and Flow 5's toast ship here

### Task 2.4: Start the session from main

**Status:** done — `b2e922d`

- Files: Create `cmd/printago-buddy/homeassistant.go`, `cmd/printago-buddy/homeassistant_test.go`, Modify `cmd/printago-buddy/main.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./cmd/printago-buddy/ -count=1 -run TestStartHomeAssistant`
- Acceptance:
  - An empty URL or an empty token returns nil and does not call the plugs setter
  - Both values call the setter once with a `Plugs` whose `Status()` is `connecting`, and return that same value
  - `main` starts `Run` on the process context that `SIGINT` and `SIGTERM` cancel
- Out of scope: README text

### Task 2.5: Document the operator settings

**Status:** done — `032fb1f`

- Files: Modify `README.md`, `.env.example`, `AGENTS.md`
- TDD: no
- UI flow: N/A
- Verify: `grep -q HOME_ASSISTANT_URL README.md && grep -q HOME_ASSISTANT_TOKEN README.md && grep -q HOME_ASSISTANT_URL .env.example && grep -q HOME_ASSISTANT_TOKEN .env.example && grep -q HOME_ASSISTANT_URL AGENTS.md && grep -q /printers/power AGENTS.md && grep -q internal/homeassistant AGENTS.md`
- Acceptance:
  - README lists both variables as optional and says an empty value leaves the printer page without plug buttons
  - `.env.example` contains both names
  - `AGENTS.md` lists `POST /printers/power`, both variables, and `internal/homeassistant`
  - `docker-compose.yml` is unchanged
- Out of scope: Code behaviour
