# Public surface

The daemon still has no login. Anyone who can open the port can call these routes. The browser never receives the API key or a broker URL.

`/` still redirects to `/queue`.

## `GET /queue`

Existing page. Compatibility: **breaking** (the 10-second reload and `#last-refresh` go away).

Response: `200` HTML.

The page always includes:

- `#live-status` with the text `Connecting…` in the first response.
- `#queue-live`, containing `.error` when the server has a banner, then `#smart-queue-toggle`, then either the jobs table or the text `No pending print jobs.`
- Each job row as `<tr id="job-{id}">`.
- `#half-life-input` outside `#queue-live`.
- A script that opens the socket and submits the four queue forms with `fetch`. The confirm questions on the smart queue switch and on Cancel stay in the form `onsubmit`.

`GET /queue?error=disk%20full` shows `disk full` in `.error` in that first response. The first `snapshot` replaces `#queue-live`. When that snapshot has a server banner, `.error` is that banner. When it has no server banner, `.error` is absent. Either way the query text is gone. A query error is not kept the way an action error is.

Valid: `GET /queue` with one visible pending job returns `#job-{id}` and `#live-status` reading `Connecting…`.

Invalid result: there is no invalid `GET`. A missing plan still shows `Calculating…`.

## `GET /live?page=queue`

New route. Compatibility: **new**.

The server upgrades that request to a WebSocket. The browser sends no text frames. The server ignores any text frame it receives. The first server frame is a `snapshot`, and it is the same view a `GET /queue` would render at that moment.

`page=queue` is this socket. `page=printers` is specified by [printers-page](../printers-page/). Any other value is `400` and body `unknown page`, with no upgrade.

A GET that does not ask to upgrade: `400`.

Messages are JSON text frames.

| `type` | Fields | What the browser does |
|---|---|---|
| `snapshot` | `html` | Replaces the `#queue-live` element with `html`. `html` includes the element `id="queue-live"`. |
| `upsert` | `id`, `section` (`normal` or `low`), `before` (a job id or `""`), `html` | `html` is `<tr id="job-{id}">…</tr>`. Replaces that row when it exists, otherwise inserts it. `before` is the id of the following row. `""` means the last row of `section`. |
| `remove` | `id` | Removes `#job-{id}`. |

The server sends a `snapshot`, and does not send `upsert` or `remove`, when any of these change: the table appears or disappears, the low-priority divider appears or disappears, the best-matching column appears or disappears, or the server banner text changes.

`upsert` and `remove` leave `.error` as it is. A `snapshot` sets `.error` from the server banner. When that banner is non-empty, it replaces an action error. When a `snapshot` has no server banner, an action error from a failed post stays.

Valid: after the upgrade the first frame is `{"type":"snapshot","html":"<div id=\"queue-live\">…</div>"}`.

Invalid: `GET /live?page=other` returns `400` with body `unknown page`.

`#live-status` is `Live` after the first `snapshot` is applied, and `Reconnecting…` when a socket that had opened then closes. Until the first open, it stays `Connecting…`. The script connects again after 1s, then 2s, then 4s, then every 15s. When the document becomes visible, or on `pageshow`, it connects immediately if the socket is not open. A `204` does not change the table. The following socket frame does.

The socket stays open across 15 seconds of silence. The HTTP server's write timeout must not close it.

## Queue posts

Existing routes. Compatibility: **additive**.

`POST /smart-queue`, `POST /prioritize-job`, `POST /cancel-job`, and `POST /half-life` read the same form fields as today.

A body that fails to parse, or a body over 1024 bytes, is `400` with body `bad request`. Any method other than `POST` is `405` with body `method not allowed`.

With header `X-Buddy-Inline: 1`:

- Success is `204` with an empty body. The script clears the action error.
- A rejected action is `422` with `Content-Type: text/plain; charset=utf-8` and the message as the body. The script shows that body in `.error`.

The body text is:

| Condition | Body |
|---|---|
| Job id fails `^[a-z0-9]{24}$` | `invalid job id` |
| `enabled` is not `on` or `off` | `invalid smart queue value` |
| Half-life is invalid | `Invalid half-life: ` plus the submitted value |
| Prioritize fails | `Failed to prioritize job: ` plus the cause |
| Cancel fails | `Failed to cancel job: ` plus the cause |
| Smart queue enable or disable fails | `Smart queue update failed: ` plus the cause |
| Half-life save fails | `Failed to save half-life: ` plus the cause |
| Scheduler is missing | `Failed to save half-life: smart queue is not running` |

Without that header, success and those rejections stay `303` to `/queue` or `/queue?error=`, as they do today.

Valid: `POST /cancel-job` with `X-Buddy-Inline: 1` and `id=abcdefghijklmnopqrstuvwx` for a visible job returns `204`, and a later socket frame removes `#job-abcdefghijklmnopqrstuvwx`.

Invalid: `POST /prioritize-job` with `X-Buddy-Inline: 1` and `id=nope` returns `422` with body `invalid job id`, leaves the table unchanged, and does not record a mark.
