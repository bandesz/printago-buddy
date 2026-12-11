# Public surface

Five new routes, all `additive`. The daemon has no login. `GET /printers`, `GET /live?page=printers`, and `POST /printers/ready` are unchanged. `POST /cancel-job` still belongs to the queue page.

Job posts call Printago with `{"printJobIds":["<id>"]}` and require `queue.manage`. Printer posts call `POST /v1/printer-commands/send` with `{"ids":["<printer id>"],"command":...}` and require `printer.control`.

Every route accepts `POST` only. Any other method is `405` and the body `method not allowed`. The body is limited to 1024 bytes. A body that is not a form is `400` and the body `bad request`.

Inline means the request has `X-Buddy-Inline: 1`. Inline success is `204` with an empty body. Inline failure is `422`, `Content-Type: text/plain; charset=utf-8`, and the text below. A non-inline success is `303` to `/printers`. A non-inline failure is `303` to `/printers?error=` plus that text, with spaces encoded as `%20`.

The server does not check that a job id is the printer's current job. After inline or non-inline success, the handler refreshes the hub on a 10 second background context. The request context timeout is 10 seconds.

## `POST /printers/jobs/pause`

Form field `id`, matching `^[a-z0-9]{24}$`. Printago `PATCH /v1/print-jobs/pause`.

| Result | Inline body |
|---|---|
| Invalid id | `invalid job id` |
| Printago error | `Failed to pause print: ` plus the cause |

Valid: `id=aaaaaaaaaaaaaaaaaaaaaaaa` and `X-Buddy-Inline: 1` → `204`.
Invalid: `id=nope` and `X-Buddy-Inline: 1` → `422` body `invalid job id`.

## `POST /printers/jobs/resume`

Same inputs and status codes as pause. Printago `PATCH /v1/print-jobs/resume`. The Printago error text is `Failed to resume print: ` plus the cause.

Valid: `id=aaaaaaaaaaaaaaaaaaaaaaaa` and `X-Buddy-Inline: 1` → `204`.
Invalid: `id=nope` and `X-Buddy-Inline: 1` → `422` body `invalid job id`.

## `POST /printers/jobs/cancel`

Same inputs and status codes as pause. Printago `PATCH /v1/print-jobs/cancel` through the existing `CancelPrintJob`. The Printago error text is `Failed to cancel print: ` plus the cause.

Valid: `id=aaaaaaaaaaaaaaaaaaaaaaaa` and `X-Buddy-Inline: 1` → `204`.
Invalid: `id=nope` and `X-Buddy-Inline: 1` → `422` body `invalid job id`.

## `POST /printers/command`

Form fields `id` (printer id, `^[a-z0-9]{24}$`) and `command` (`pause`, `resume`, or `stop`). Printago command object is `{"command":"<command>"}`.

| Result | Inline body |
|---|---|
| Invalid id | `invalid printer id` |
| `command` is anything else, including empty | `invalid printer command` |
| Printago error | `Failed to pause printer: `, `Failed to resume printer: `, or `Failed to stop printer: `, plus the cause |

Valid: `id=aaaaaaaaaaaaaaaaaaaaaaaa&command=pause` and `X-Buddy-Inline: 1` → `204`.
Invalid: `id=aaaaaaaaaaaaaaaaaaaaaaaa&command=light` and `X-Buddy-Inline: 1` → `422` body `invalid printer command`.

## `POST /printers/light`

Form fields `id` (printer id), `light=chamber`, and `state` (`on` or `off`). Printago command object is `{"command":"led-control","light":"chamber_light","state":"<state>"}`.

| Result | Inline body |
|---|---|
| Invalid id | `invalid printer id` |
| `light` is anything other than `chamber` | `invalid light` |
| `state` is anything other than `on` or `off` | `invalid light state` |
| Printago error | `Failed to set chamber light: ` plus the cause |

Valid: `id=aaaaaaaaaaaaaaaaaaaaaaaa&light=chamber&state=on` and `X-Buddy-Inline: 1` → `204`.
Invalid: the same post with `light=work` → `422` body `invalid light`.
