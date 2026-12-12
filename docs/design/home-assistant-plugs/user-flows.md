# User flows

The actor is the operator, at the machine that can open the printer page. Printer names in the examples are `A01-P1S` unless a step says otherwise. That name controls `switch.a01_p1s_plug`.

The slug is the printer name in lowercase. Each run of characters outside `a-z` and `0-9` becomes one underscore. Underscores at either end are removed. An empty slug has no entity id.

## Flow 1: See plug state

**Actor:** operator
**Precondition:** `HOME_ASSISTANT_URL` and `HOME_ASSISTANT_TOKEN` are both non-empty after trim, and the WebSocket has reached `data-ha="up"`. The operator is on `/printers`.

**Steps:**
1. The page is showing → each printer card header has `#plug-{printerId}` immediately before `#ready-{printerId}`.
2. The derived switch state is `on` → the button is green (`class="plug-on"`, `data-state="on"`), and its confirm is `Turn off {name}?`.
3. The derived switch state is `off` → the button is blue (`class="plug-off"`, `data-state="off"`), and its confirm is `Turn on {name}?`.
4. Home Assistant has no such entity, the state is neither `on` nor `off`, or the slug is empty → the button is grey (`class="plug-unavailable"`, `data-state="unavailable"`), disabled, and has no confirm.
5. Someone changes that plug in Home Assistant → the open page updates that button to green or blue with no reload and no toast.
6. The first connection attempt has not finished → every plug button is grey, `data-ha="connecting"`, and `#ha-error` stays hidden.

**Error paths:**
- Home Assistant has failed or dropped → Flow 4.
- URL or token empty → Flow 6.

## Flow 2: Turn on

**Actor:** operator
**Precondition:** Flow 1 step 3. The button is blue. The URL is `/printers`.

**Steps:**
1. Click `#plug-{printerId}` → the browser asks `Turn on {name}?`.
2. Confirm → `POST /printers/power` with `state=on` returns 204, the button becomes green, and the URL stays `/printers`.
3. Cancel → the button stays blue. Buddy does not call Home Assistant.

**Error paths:**
- The service call fails → Flow 5. The button stays blue.

## Flow 3: Turn off

**Actor:** operator
**Precondition:** Flow 1 step 2. The button is green. The printer may be Printing, Sending, or Paused. The URL is `/printers`.

**Steps:**
1. Click `#plug-{printerId}` → the browser asks `Turn off {name}?`.
2. Confirm → `POST /printers/power` with `state=off` returns 204, the button becomes blue, and the URL stays `/printers`.
3. Cancel → the button stays green. Buddy does not call Home Assistant.

**Error paths:**
- The service call fails → Flow 5. The button stays green.

## Flow 4: Home Assistant unreachable

**Actor:** operator
**Precondition:** both environment variables are set, and the session has finished a failed attempt or has dropped a live socket. The operator is on `/printers`.

**Steps:**
1. The page is showing, or a live snapshot arrives → every `#plug-{printerId}` is grey and disabled, `#printers-live` has `data-ha="down"`, and `#ha-error` shows `Home Assistant unreachable` at the top right.
2. 3000ms pass → `#ha-error` is hidden and empty.
3. Another snapshot arrives while `data-ha` is still `down` → no second toast. A grey button does not submit.
4. The socket reaches `up` again → each button matches Flow 1 steps 2–4, `data-ha="up"`, and there is no success toast.

**Error paths:**
- A direct `POST /printers/power` while `data-ha` is `down` or `connecting` → 422 `Home Assistant unreachable` for an inline post. The page script shows that text in `#ha-error` for 3000ms.

## Flow 5: A confirmed click fails

**Actor:** operator
**Precondition:** the button is green or blue, so `data-ha` is `up`. The operator confirms the dialog.

**Steps:**
1. Home Assistant rejects the call, or the 10s deadline ends → `#ha-error` shows `Failed to set printer power: {reason}` for 3000ms, the button keeps its previous colour, and the URL stays `/printers`.
2. The inline response does not add a `.error` banner.

**Error paths:**
- The printer id is well formed and not in the store → the text is `Failed to set printer power: printer not found`.
- The entity is absent or the slug is empty → `Failed to set printer power: plug not found`.
- The cached state is neither `on` nor `off` → `Failed to set printer power: plug unavailable`.
- The command queue is full → `Failed to set printer power: busy`.

## Flow 6: Home Assistant is not configured

**Actor:** operator
**Precondition:** `HOME_ASSISTANT_URL` or `HOME_ASSISTANT_TOKEN` is empty after trim.

**Steps:**
1. Open `/printers` → the cards have no `#plug-` button, `#printers-live` has no `data-ha`, and `#ha-error` stays hidden.
2. The ready checkbox, the detail panel, and the chamber light still work.

**Error paths:**
- A direct `POST /printers/power` → 422 `Home Assistant is not configured` for an inline post.

## Flow 7: No printers

**Actor:** operator
**Precondition:** the store has no printers. Both Home Assistant variables are set.

**Steps:**
1. Open `/printers` → `#printers-empty` still reads `No printers.` There is no plug button.
2. `data-ha` still follows the session (`connecting`, `up`, or `down`). A transition to `down` still runs Flow 4's toast.
