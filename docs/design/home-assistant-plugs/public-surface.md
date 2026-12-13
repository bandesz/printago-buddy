# Public surface

Compatibility of `POST /printers/power` is `new`. `GET /printers` is `additive`. The queue page, the smart-queue routes, and the Printago client methods are unchanged.

Anyone who can open the web UI can call the route. There is no new login.

## Configuration

| Variable | Required | Behaviour |
|---|---|---|
| `HOME_ASSISTANT_URL` | no | `http` or `https` base URL. Trimmed. Empty disables the feature. |
| `HOME_ASSISTANT_TOKEN` | no | Long-lived access token. Trimmed. Empty disables the feature. |

`Load` still fails only when `PRINTAGO_API_KEY` or `PRINTAGO_STORE_ID` is missing. A URL that is not `http` or `https` is stored and the session stays `down`.

## `POST /printers/power`

`POST` only. The body is a form of at most 1024 bytes.

| Field | Values |
|---|---|
| `id` | Printer id matching `^[a-z0-9]{24}$` |
| `state` | `on` or `off` |

The page sends `X-Buddy-Inline: 1`. Buddy looks up `id` in the store and calls Home Assistant for `switch.{slug}_plug`.

Valid call, inline. The printer exists, its name is `A01-P1S`, the socket is `up`, and the cached state is `off`:

```
POST /printers/power
X-Buddy-Inline: 1
Content-Type: application/x-www-form-urlencoded

id=aaaaaaaaaaaaaaaaaaaaaaaa&state=on
```

Response: **204** with an empty body. Buddy sends `switch.turn_on` for `switch.a01_p1s_plug`. The next printers view shows that button green.

Invalid call, inline. The same post with `state=maybe`:

Response: **422** `text/plain; charset=utf-8`, body `invalid power state`. Home Assistant is not called.

| Result | Inline | Full-page POST |
|---|---|---|
| Success | 204 | 303 `/printers` |
| `id` fails the pattern | 422 `invalid printer id` | 303 `/printers?error=invalid%20printer%20id` |
| `state` is not `on` or `off` | 422 `invalid power state` | 303 `/printers?error=invalid%20power%20state` |
| Id is well formed and unknown | 422 `Failed to set printer power: printer not found` | 303 with that text |
| URL or token empty | 422 `Home Assistant is not configured` | 303 with that text |
| Socket `down` or `connecting` | 422 `Home Assistant unreachable` | 303 with that text |
| Slug empty, or no such entity | 422 `Failed to set printer power: plug not found` | 303 with that text |
| Cached state is not `on` or `off` | 422 `Failed to set printer power: plug unavailable` | 303 with that text |
| Command queue full | 422 `Failed to set printer power: busy` | 303 with that text |
| Home Assistant or the deadline rejects the call | 422 `Failed to set printer power: {reason}` | 303 with that text |
| Wrong method | 405 `method not allowed` | same |
| Form body unreadable | 400 `bad request` | same |

`{reason}` is the Home Assistant `error.message`, or `err.Error()` for a deadline. The handler checks these sentinels before that prefix: unreachable, not found, unavailable.

The inline body is shown in `#ha-error` for 3000ms. It is not inserted as `.error`. A 204 from this route does not clear an existing `.error` banner. A full-page POST uses the existing `?error=` banner.

Checks run in this order: method, form parse, id pattern, state value, feature configured, printer lookup, slug, `Set`.

## `GET /printers`

When both variables are set, `#printers-live` opens with `data-ha="connecting"`, `data-ha="up"`, or `data-ha="down"`.

Each card header includes the plug immediately before the ready form.

`on`:

```html
<form method="POST" action="/printers/power" onsubmit="return confirm('Turn off A01-P1S?')"><input type="hidden" name="id" value="{id}"><input type="hidden" name="state" value="off"><button type="submit" id="plug-{id}" data-state="on" class="plug-on" aria-label="Turn off A01-P1S">{plug svg}</button></form>
```

`off` posts `state=on`, uses `class="plug-off"` and `data-state="off"`, and has no confirm.

`unavailable`:

```html
<button type="button" id="plug-{id}" data-state="unavailable" class="plug-unavailable" disabled aria-label="No plug for A01-P1S">{plug svg}</button>
```

The SVG is this element, and the button `color` is `#16a34a`, `#2563eb`, or `#94a3b8`:

```html
<svg width="20" height="20" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2v10"/><path d="M18.36 6.64a9 9 0 1 1-12.73 0"/></svg>
```

The button is outside `<template id="panel-{id}">`.

When either variable is empty, the plug markup is omitted and `data-ha` is absent.

`#ha-error` is an empty hidden element in `.page-status`, after `#data-status`. It is outside `#printers-live`.

A change of `data-ha` makes the printers live diff send a snapshot, including when every article is unchanged.

The script reads `data-ha` on startup and after each printers snapshot. `#ha-error` shows `Home Assistant unreachable` when the value becomes `down`, including when the first read is already `down`. `connecting` and `up` do not toast. A snapshot that stays `down` does not toast again.
