# Public surface

The daemon still has no login. Anyone who can open the port can call these routes, same as `/queue`. The browser never receives the API key or a broker URL.

`/` still redirects to `/queue`.

## `GET /printers`

New route. Compatibility: new.

Response: `200` HTML.

Always includes:

- `#nav-printers` as the first nav link, labeled `Printers`, with `href="/printers"`. On this page it has class `active`. The **Print Queue** link is second.
- A heading `Printers`.
- `#live-status` reading `Connecting…`.
- `#data-status` immediately after `#live-status`, outside `#printers-live`. Its text is `Store.DataStatusText()` (`""` or `Data is stale`).
- `#printers-live`.
- `body` attributes `data-live-page="printers"` and `data-live-root="printers-live"`.
- The shared live script. It does not call `location.reload()`.

`#printers-live` contains `.error` when the server has a banner, then either `#printers-empty` (`No printers.`) or `#printers` with one `article` per printer.

Query `error`, when non-empty, is shown in `.error` in that first response. The first `snapshot` replaces `#printers-live`. When that snapshot has a server banner, `.error` is that banner. When it has none, `.error` is absent. The query text is not kept the way an action error is.

The handler reads the store and the smart queue snapshot as `architecture.md` describes. It does not enable, disable, or recompute the plan.

Valid: a browser `GET /printers` with one online idle printer and an empty pending list renders `#printer-{id}` with `data-status="unmatched"`, `#live-status` reading `Connecting…`, and an empty `#data-status`.

Invalid result: there is no invalid `GET`. A printers-load failure still returns `200` with `.error` and no blocks.

`GET /queue` also renders `#nav-printers` first, and that link is not active. `GET /queue` sets `data-live-page="queue"` and `data-live-root="queue-live"`. Its socket URL stays `/live?page=queue`.

## `GET /live?page=printers`

Existing route, new `page` value. Compatibility: additive.

The server upgrades that request to a WebSocket. The browser sends no text frames. The server ignores any text frame it receives. The first server frame is a `snapshot` of the printers view, then a `data-status` frame. A queue socket does not receive printer `snapshot`, `upsert`, or `remove` frames. A printers socket does not receive queue row frames.

`page` any value other than `queue` or `printers`, including `other`: `400` and body `unknown page`, with no upgrade.

A GET that does not ask to upgrade: `400`.

Messages are JSON text frames.

| `type` | Fields | What the browser does |
|---|---|---|
| `snapshot` | `html` | Replaces `#printers-live` with `html`. `html` includes `id="printers-live"`. |
| `upsert` | `id` (printer id), `before` (a printer id or `""`), `html` | `html` is `<article id="printer-{id}">…</article>`. Replaces that article when it exists, otherwise inserts it in `#printers`. `before` is the id of the following printer. `""` means last. |
| `remove` | `id` | Removes `#printer-{id}`. |
| `data-status` | `text` (`Data is stale` or `""`) | Sets `#data-status` to `text`. Does not change `#printers-live` or `#live-status`. |

The server sends a `snapshot`, and does not send `upsert` or `remove`, when the banner text changes or the grid appears or disappears.

`upsert` and `remove` leave `.error` as it is. A `snapshot` sets `.error` from the server banner. When that banner is non-empty, it replaces an action error. When a `snapshot` has no server banner, an action error from a failed post stays.

`#live-status` is `Live` after the first `snapshot` is applied, and `Reconnecting…` when a socket that had opened then closes. Until the first open, it stays `Connecting…`. Reconnect delays stay 1s, 2s, 4s, then 15s, and a visible document or `pageshow` connects immediately when the socket is not open.

Valid: after the upgrade the first frame is `{"type":"snapshot","html":"<div id=\"printers-live\">…</div>"}`.

Invalid: `GET /live?page=other` returns `400` with body `unknown page`.

`GET /live?page=queue` is unchanged, including its `data-status` frame.

## `POST /printers/ready`

New route. Compatibility: new.

Form body: `id` (Printago printer id, `^[a-z0-9]{24}$`) and `ready` (`on` or `off`).

The API key needs `printer.ready`. The handler calls `PATCH /v1/printers/confirm-ready` with `{"ids":["<id>"],"ready":true}` when `ready=on`, and `"ready":false` when `ready=off`.

A body that fails to parse, or a body over 1024 bytes, is `400` with body `bad request`. `GET /printers/ready` is `405` with body `method not allowed`.

With header `X-Buddy-Inline: 1`:

- Success is `204` with an empty body. The script clears the action error. The checkbox changes on the following socket frame.
- A rejected action is `422` with `Content-Type: text/plain; charset=utf-8` and the message as the body. The script shows that body in `.error`. The blocks stay.

The body text is:

| Condition | Body |
|---|---|
| `id` fails `^[a-z0-9]{24}$` | `invalid printer id` |
| `ready` is not `on` or `off` | `invalid ready value` |
| Printago rejects the update | `Failed to update printer ready: ` plus the cause |

Without that header, success is `303` to `/printers`. Those rejections are `303` to `/printers?error=` with the same text.

The control is a form inside the article:

```html
<form method="POST" action="/printers/ready">
  <input type="hidden" name="id" value="{printer id}">
  <input type="hidden" name="ready" value="on">
  <input id="ready-{printer id}" type="checkbox" onchange="this.form.submit()">
</form>
```

`ready` is `on` when the checkbox is unchecked, and `off` when it is checked. The checkbox has no `name`. When `data-status` is `running`, the checkbox is `disabled` and has no `onchange`.

Valid: `POST /printers/ready` with `X-Buddy-Inline: 1`, `id=abcdefghijklmnopqrstuvwx`, and `ready=on` → `204`, and a later socket frame renders `#ready-abcdefghijklmnopqrstuvwx` checked.

Invalid: `POST /printers/ready` with `X-Buddy-Inline: 1`, `id=nope`, and `ready=on` → `422` with body `invalid printer id`. `.error` shows `invalid printer id`. `#printer-abcdefghijklmnopqrstuvwx` stays.

## Printago calls this page adds

These are not Buddy routes. The page does not call them. The store's refresh and `ConfirmPrinterReady` do.

| Call | Permission | Used when |
|---|---|---|
| `GET /v1/printers` | `printer.view` | The existing printer snapshot and the one-minute printer refresh. The decoded printer gains `isOnline`, `confirmedReady`, and `printingJobId`. |
| `PATCH /v1/printers/confirm-ready` | `printer.ready` | `POST /printers/ready` |
| `GET /v1/print-jobs?status=printing\|paused\|sending-to-printer&hidden=false&limit=200&sort=queueOrder&include=partBuild` | `queue.view` | The connect snapshot and the one-minute active-job refresh |
| `GET /v1/print-jobs/{id}?include=partBuild` | `queue.view` | That same refresh, for a `printingJobId` that is not in the three status lists |
| `GET /v1/print-jobs/{id}/telemetry` | `queue.view` | That same refresh, for each current job |
| `POST /v1/print-jobs/queue/group-matching` | the permission the smart queue poll already uses | Smart queue is off, the match key changed, pending jobs exist, and at least one printer is online with no current job |
| `GET /v1/print-jobs/{id}/matching-troubleshoot` | the permission the smart queue poll already uses | That group-matching response has `firstFailedCheck` `tags-match` |

`GET /v1/print-jobs?status=pending` is unchanged. The printers view reads it from the store.
