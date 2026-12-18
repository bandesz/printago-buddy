# AGENTS.md

This file provides guidance to WARP (warp.dev) when working with code in this repository.

## Project Overview

`printago-buddy` is a Go daemon that runs in a Docker container. The module is `github.com/bandesz/printago-buddy` and requires Go 1.27+.

It runs cron-like background jobs against the [Printago API](https://developers.printago.io/). The Printago OpenAPI spec is saved at `docs/printago-api-swagger.json`.

### Current jobs

| Job | Schedule | Description |
|-----|----------|-------------|
| `FilamentTaggerJob` | every minute (`* * * * *`) | Queries all printers and their loaded filaments (AMS slots and external spools), then updates each printer's tags with entries of the form `filament_<snake_case_name>` (e.g. `filament_pla_basic_magenta`). Non-filament tags are preserved. |
| Smart queue scheduler | relevant changes after 500 ms of quiet, plus reconciliation | Plans oldest first within priority lanes. Off shows preview. On reserves jobs and dispatches when ready. Disable restores matching and saved merging, then clears holds and printer reservations. |

See [updates and outages](README.md#updates-and-outages) for the full REST schedule. Broker loss immediately pauses automated writes including retries, cleanup and filament tags. Keep cached views and manual controls until synchronization completes.

## Printago API Calls & Required Permissions

All requests are authenticated with `Authorization: ApiKey <key>` and scoped to a store via `X-Printago-StoreId`. The API key must carry the following permissions:

| Method | Path | Permission | Client method |
|--------|------|------------|---------------|
| `GET` | `/v1/printers` | `printer.view` | `GetPrinters` |
| `GET` | `/v1/printer-slots` | `printer.view` | `GetPrinterSlots` |
| `GET` | `/v1/materials` | `material.view` | `GetMaterials` |
| `GET` | `/v1/materials/variants` | `material.view` | `GetMaterialVariants` |
| `PATCH` | `/v1/printers/{id}` | `printer.edit` | `UpdatePrinterTags` |
| `PATCH` | `/v1/printers/confirm-ready` | `printer.ready` | `ConfirmPrinterReady` |
| `POST` | `/v1/printer-commands/send` | `printer.control` | `SendPrinterCommand`, `SetChamberLight` |
| `GET` | `/v1/print-jobs` | `queue.view` | `GetPrintJobs`, `GetPrintJobsByStatus` |
| `GET` | `/v1/print-jobs/{id}` | `queue.view` | `GetPrintJob` |
| `GET` | `/v1/print-jobs/{id}/matching-troubleshoot` | `queue.view` | `MatchingTroubleshoot` |
| `POST` | `/v1/print-jobs/queue/group-matching` | Verify in test store | `GroupMatching` |
| `POST` | `/v1/print-jobs/queue/run` | Verify in test store | `RunQueue` |
| `GET` | `/v1/part-material-assignments` | `part.view` | `GetPartMaterialAssignments` |
| `PATCH` | `/v1/print-jobs/pause` | `queue.manage` | `PausePrintJob` |
| `PATCH` | `/v1/print-jobs/resume` | `queue.manage` | `ResumePrintJob` |
| `PATCH` | `/v1/print-jobs/cancel` | `queue.manage` | `CancelPrintJob` |
| `PATCH` | `/v1/print-jobs/move-to-queue-front` | `queue.override` | `PrioritizePrintJob` |
| `PATCH` | `/v1/print-jobs/{id}` | `job.edit.all` | `UpdatePrintJobTags` |
| `PATCH` | `/v1/print-jobs/tags` | `job.edit.all` | `SetPrintJobUserTags` |
| `GET` | `/v1/settings/store` | `settings.view` | `GetStoreSettings` |
| `PATCH` | `/v1/settings/store` | `settings.edit` | `UpdateStoreSettings` |

The bundled spec omits group matching, queue run and bulk tags. The bulk tag permission follows the [existing contract](docs/design/smart-queue-reconcile/public-surface.md). Verify all three in a test store before rollout.

## Commands

**Build**
```sh
go build -o bin/printago-buddy ./cmd/printago-buddy
```

**Run** (requires env vars — see Configuration)
```sh
go run ./cmd/printago-buddy
```

**Test**
```sh
go test ./...
```

**Run a single test**
```sh
go test ./path/to/package -run TestFunctionName
```

**Lint** (requires `golangci-lint`)
```sh
golangci-lint run ./...
```

## Configuration

Use one daemon and one persisted state file per store. The switch, priority IDs and merging snapshot survive upgrades and shutdown. Legacy half-life data is ignored and removed on save. The half-life route is retired and `QUEUE_POLL_INTERVAL` is ignored. See the [operator checklist](README.md#upgrade-and-rollback-checklist).

| Variable | Required | Description |
|----------|----------|-------------|
| `PRINTAGO_API_KEY` | yes | Printago API key (prefixed `ApiKey` internally) |
| `PRINTAGO_STORE_ID` | yes | Printago store ID |
| `WEB_PORT` | no | Port for the web UI (default: `8889`) |
| `SMART_QUEUE_STATE_FILE` | no | Smart queue state file (default: `/data/smart-queue.json`) |
| `HOME_ASSISTANT_URL` | no | Home Assistant base URL (`http` or `https`) for the printer plug WebSocket |
| `HOME_ASSISTANT_TOKEN` | no | Home Assistant long-lived access token for that WebSocket |

The process exits immediately on startup if either required variable is missing. An empty `HOME_ASSISTANT_URL` or an empty `HOME_ASSISTANT_TOKEN` leaves the printer page without plug buttons, and the daemon still starts.

## Code Structure

- `cmd/printago-buddy/main.go` — entry point; loads config, builds `printago.NewStore` around the REST client, passes that store to the MQTT session, the smart queue scheduler, the filament tagger, and the web server, and runs them under a shared cancellation context. The optional plug session and filament cron stop with the other workers on SIGINT or SIGTERM. Drain is bounded to 60 seconds and preserves the switch.
- `internal/config/` — loads and validates environment-variable configuration (including optional `WEB_PORT`, `SMART_QUEUE_STATE_FILE`, `HOME_ASSISTANT_URL`, and `HOME_ASSISTANT_TOKEN`)
- `internal/realtime/` — Printago MQTT session; `Session.Run` dials `wss://realtime.printago.io` and verifies the server certificate. It stays connected to the store topics, and entity MQTT messages update `printago.Store`
- `internal/homeassistant/` — Home Assistant WebSocket session. The plug id comes from the printer name (`A01-P1S` → `switch.a01_p1s_plug`). `Session.Run` dials `HOME_ASSISTANT_URL` with `HOME_ASSISTANT_TOKEN`. Either value empty skips the session, and the daemon still starts
- `internal/smartqueue/` — event-driven scheduler and planner. Enable and disable persist the desired switch and update matching settings. Tag reconciliation runs in the background.
- `internal/printago/` — Printago REST API client, in-memory store, and type definitions
  - `types.go` — `Printer`, `PrinterSlot`, `Material`, `MaterialVariant`, `PrintJob`, `PartMaterialAssignment` and related types
  - `client.go` — `Client` with methods `GetPrinters`, `GetPrinterSlots`, `GetMaterials`, `GetMaterialVariants`, `UpdatePrinterTags`, `GetPrintJobs`, `GetPartMaterialAssignments`, `CancelPrintJob`, `PausePrintJob`, `ResumePrintJob`, `SendPrinterCommand`, `SetChamberLight`, `PrioritizePrintJob`, `GetStoreSettings`, `UpdateStoreSettings`, `UpdatePrintJobTags`, `SetPrintJobUserTags`, `GroupMatching`, `MatchingTroubleshoot`, `RunQueue`; also exports `ClientInterface` (used for dependency injection in jobs, the scheduler, and the web server)
  - `store.go` — `printago.Store` is the reader for printers, slots, materials, variants, part assignments, and print jobs. It applies ordered MQTT changes and reconciles snapshots over REST. Failed refreshes retain the last good copy. Telemetry comes only from MQTT.
- `internal/jobs/` — cron job implementations
  - `filament_tagger.go` — `FilamentTaggerJob`
- `internal/web/` — HTTP server and print queue UI
  - `server.go` — `Server`; stores the smart queue scheduler, registers routes (`/queue`, `GET /printers`, `POST /printers/ready`, `POST /printers/jobs/pause`, `POST /printers/jobs/resume`, `POST /printers/jobs/cancel`, `POST /printers/command`, `POST /printers/light`, `POST /printers/power`, `/smart-queue`, `/cancel-job`, `/prioritize-job`, `GET /live`), and serves on `WEB_PORT`. The three job posts call `PausePrintJob`, `ResumePrintJob`, and `CancelPrintJob` and require `queue.manage`. `POST /printers/command` and `POST /printers/light` call `SendPrinterCommand` and `SetChamberLight` and require `printer.control`. `POST /printers/power` turns that printer's plug on or off. Turning off asks for confirmation. Turning on does not. A missing plug is a grey icon. `POST /cancel-job` still belongs to the queue page. `#data-status` reports broker and synchronization health immediately. `GET /printers` reads the store and subscribes with `GET /live?page=printers`. Printers-page progress comes from printer-stats. A failed-job overlay comes from `errorMessage`.
  - `handlers.go` — request handlers. `live_view.go` builds the queue view from shared data and the current plan
  - `matcher.go` — `RankPrinters`; ranks printers by filament compatibility for a given job's `PartMaterialAssignment` list
  - `templates/` — embedded HTML templates
- `docs/printago-api-swagger.json` — Printago OpenAPI 3.1 spec (do not edit manually)
- Build output goes to `bin/printago-buddy`; the `bin/` directory is gitignored
- No vendor directory; dependencies are managed via Go modules (`go.mod`)

## Adding a new job

1. Create `internal/jobs/<name>.go` implementing a `Run()` method.
   - Accept `printago.ClientInterface` (not `*printago.Client`) so the job is straightforward to unit-test with a mock.
2. Register it in `cmd/printago-buddy/main.go` with `c.AddJob(schedule, job)`.
