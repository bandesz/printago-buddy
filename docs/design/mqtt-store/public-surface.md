# Public surface

The daemon still has no login. Anyone who can open the port can call these routes. The browser never receives the API key or a broker URL.

No new route. `POST /smart-queue`, `POST /prioritize-job`, `POST /cancel-job`, and `POST /half-life` stay as live-updates specifies them.

## `GET /queue`

Existing page. Compatibility: **additive**.

Response: `200` HTML.

Beside `#live-status`, outside `#queue-live`, the page includes `<span id="data-status"></span>` immediately after `<span id="live-status">`. The first response still sets `#live-status` to `Connecting…`.

`#data-status` text is empty when `Store.DataStatusText()` is empty. It is `Data is stale` when that method returns `Data is stale`. A first load that has never succeeded still shows the existing `Failed to load…` banner and leaves `#data-status` empty.

Valid: a fresh `GET /queue` contains an empty `#data-status` and `#live-status` reading `Connecting…`.

Invalid result: there is no new invalid `GET /queue`.

## `GET /live?page=queue`

Existing socket. Compatibility: **additive**.

`snapshot`, `upsert`, and `remove` stay as live-updates specifies them. `page=printers` is specified by [printers-page](../printers-page/). Any other unknown page is `400` with body `unknown page`.

One new frame:

| `type` | Fields | What the browser does |
|---|---|---|
| `data-status` | `text` (`Data is stale` or `""`) | Sets `#data-status` to `text`. Does not change `#queue-live`, `#half-life-input`, or `#live-status`. |

The wire object always includes `text`, including when it is empty:

```json
{"type":"data-status","text":""}
```

```json
{"type":"data-status","text":"Data is stale"}
```

Every accepted socket sends this frame once, immediately after the `snapshot`. It sends the frame again only when `DataStatusText()` changes.

A `data-status` frame does not replace a row and does not clear or set `.error`.

Valid: `{"type":"data-status","text":"Data is stale"}` shows that text and leaves `#job-{id}` in place.

Invalid: `GET /live?page=other` returns `400` with body `unknown page`.
