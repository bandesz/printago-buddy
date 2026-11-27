# Public surface

The daemon still has no login. Anyone who can open the port can call these routes, same as `/queue`.

`/` still redirects to `/queue`.

## `GET /printers`

New route. Compatibility: new.

Response: `200` HTML.

Always includes:

- `#nav-printers` as the first nav link, labeled `Printers`, with `href="/printers"`. On this page it has class `active`. The **Print Queue** link is second.
- A heading `Printers`.
- `#last-refresh`.
- A script that calls `location.reload()` after `10000` milliseconds.

Query `error`, when non-empty, is shown in `.error`.

The handler reads printers, slots, materials, variants, pending jobs, active jobs, and telemetry as `architecture.md` describes. It reads the smart queue snapshot. It does not enable, disable, or recompute the plan.

Valid: a browser `GET /printers` with one online idle printer and an empty pending list renders `#printer-{id}` with `data-status="unmatched"`.

Invalid result: there is no invalid `GET`. A printers-load failure still returns `200` with `.error` and no blocks.

`GET /queue` also renders `#nav-printers` first, and that link is not active.

## `POST /printers/ready`

New route. Compatibility: new.

Form body: `id` (Printago printer id, `^[a-z0-9]{24}$`) and `ready` (`on` or `off`).

The API key needs `printer.ready`. The handler calls `PATCH /v1/printers/confirm-ready` with `{"ids":["<id>"],"ready":true}` when `ready=on`, and `"ready":false` when `ready=off`.

Success: `303` to `/printers`.

`id` that fails the pattern: `303` to `/printers?error=invalid%20printer%20id`.

`ready` any other value: `303` to `/printers?error=invalid%20ready%20value`.

Printago rejects the update: `303` to `/printers?error=` with `Failed to update printer ready: ` plus the cause.

`GET /printers/ready`: `405` and body `method not allowed`.

A form body that fails to parse, or a body over 1024 bytes: `400` and body `bad request`.

The control is a form:

```html
<form method="POST" action="/printers/ready">
  <input type="hidden" name="id" value="{printer id}">
  <input type="hidden" name="ready" value="on">
  <input id="ready-{printer id}" type="checkbox" onchange="this.form.submit()">
</form>
```

`ready` is `on` when the checkbox is unchecked, and `off` when it is checked. The checkbox has no `name`. When `data-status` is `running`, the checkbox is `disabled` and has no `onchange`.

Valid: `POST /printers/ready` with `id=abcdefghijklmnopqrstuvwx` and `ready=on` → `303` to `/printers`, and the following `GET` renders `#ready-abcdefghijklmnopqrstuvwx` checked.

Invalid: `POST /printers/ready` with `id=nope` and `ready=on` → `303` to `/printers?error=invalid%20printer%20id`, and `.error` shows `invalid printer id`.

## Printago calls this page adds

These are not Buddy routes. They are the new client methods behind the page.

| Call | Permission | Used when |
|---|---|---|
| `GET /v1/printers` | `printer.view` | Every `GET /printers`. The decoded printer gains `isOnline`, `confirmedReady`, and `printingJobId`. |
| `PATCH /v1/printers/confirm-ready` | `printer.ready` | `POST /printers/ready` |
| `GET /v1/print-jobs/{id}?include=partBuild` | `queue.view` | Each non-empty `printingJobId` |
| `GET /v1/print-jobs?status=printing\|paused\|sending-to-printer&hidden=false&limit=200&sort=queueOrder&include=partBuild` | `queue.view` | Every `GET /printers` that already loaded printers |
| `GET /v1/print-jobs/{id}/telemetry` | `queue.view` | Each known current job in `printing`, `paused`, `sending-to-printer`, or `failed` |
| `POST /v1/print-jobs/queue/group-matching` | the permission the smart queue poll already uses | Smart queue is off, pending jobs exist, and at least one printer is online with no current job |
| `GET /v1/print-jobs/{id}/matching-troubleshoot` | the permission the smart queue poll already uses | That group-matching response has `firstFailedCheck` `tags-match` |

`GET /v1/print-jobs?status=pending` is unchanged.
