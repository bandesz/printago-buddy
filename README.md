# printago-buddy

A lightweight Go daemon that runs background jobs against the [Printago](https://printago.io) API.
It is designed to run as a Docker container alongside your existing Printago setup.

## What it does

### FilamentTagger job

Runs every minute. For every printer in your store it:

1. Reads all filament slots (AMS slots and external spools).
2. Resolves each slot to a material and, where available, a specific variant.
3. Writes tags of the form `filament_<snake_case_name>` to the printer (e.g. `filament_pla_basic_magenta`).

Any tags that do **not** start with `filament_` are preserved unchanged, so your own custom tags are never removed.

This lets you search and filter printers in Printago by their currently loaded filament — for example, to find all printers that have a specific colour or material type loaded.

### Smart Queue

Open [the queue](http://localhost:8889/queue) and [the printers page](http://localhost:8889/printers) on a trusted network. Both pages show the same numbered plan, including individual copies in grouped jobs. Match the setup number, job, filament colors and required plate across pages. Printer progress comes from MQTT. The availability estimate uses confirmed idle printers and fresh remaining times for running printers. It disappears without reliable data.

- **Off** shows **Preview** and separate **Filament Matches** on the queue. Buddy makes no new reservations and dispatches no jobs. Printago's own matching may run. Manual controls, disable cleanup and the minute-by-minute filament tagger can still write.
- **On** pauses Printago's automatic matching and plate merging. Buddy reconciles `buddy-hold` and `printer.id`, publishes reserved jobs as **Assignment** and **Next**, and runs the queue when reservations match and printers are ready.
- **Turning off** restores matching and the saved merging setting, then clears reservations in the background. Stopping Buddy preserves the desired switch and remote settings.

Buddy considers visible, readable pending jobs, excluding merged children. It tries prioritized normal jobs, normal jobs, prioritized low jobs and low jobs in that order. Printago must allow low priority for either low lane to run. Within each lane the oldest creation time wins, then job ID. Prioritizing marks a job in Buddy and, while off, also moves it to the front in Printago.

Buddy can move an earlier job to another compatible printer to fit a later one without dropping the earlier job. It then maximizes plate matches, favoring earlier jobs on ties. The original plate requirement stays in Printago. Model, nozzle, material and other tag requirements still apply.

### Updates and outages

MQTT updates the shared store immediately. Scheduling waits for 500 ms of quiet after relevant changes. Page loads and progress updates do not trigger matching. Buddy takes a snapshot on connection and reconciles over REST on this schedule.

| Data | Refresh |
|---|---|
| Store settings | Every 60 seconds and after relevant writes |
| Pending jobs | Every 5 minutes |
| Active jobs | Every 15 minutes and recovery of missing referenced jobs |
| Printers and slots | Every 30 minutes |
| Materials and variants | Every 6 hours |
| Part assignments | MQTT and on demand for missing part IDs |
| Group matching | Relevant changes and every 5 minutes for a nonempty eligible queue |
| Matching diagnostics | On demand for tag failures when evidence needs refreshing |
| Printer telemetry | MQTT only |

**Connection lost · Automation paused** means the Printago broker disconnected. Cached views and manual controls remain available. Buddy retains the switch and reservations and pauses automated writes immediately, including retries, cleanup and filament tagging. Recovery reads continue. Printago may already have accepted an in-flight write. Check actual job and printer state before intervening.

During **Synchronizing data**, Buddy restores subscriptions, loads critical data and applies queued changes. **Incomplete data · Automation paused** indicates a failed critical load. Automation resumes after synchronization. The browser's own live connection indicator tracks a separate WebSocket to Buddy.

### Printer plugs

The printer page can turn each printer's mains plug on or off through Home Assistant. Buddy opens a WebSocket to `HOME_ASSISTANT_URL` and authenticates with `HOME_ASSISTANT_TOKEN`. The plug id comes from the printer name: `A01-P1S` controls `switch.a01_p1s_plug`. Turning a plug off asks for confirmation. Turning it on does not. A missing plug is a grey icon. An empty `HOME_ASSISTANT_URL` or an empty `HOME_ASSISTANT_TOKEN` leaves the printer page without plug buttons, and the daemon still starts.

## Requirements

- A [Printago](https://printago.io) account with an API key (see [API key permissions](#api-key-permissions) below)
- Docker (recommended) **or** Go 1.27+

## Quick start with Docker Compose

1. Copy the example environment file and fill in your credentials:

   ```sh
   cp .env.example .env
   # edit .env
   ```

   `.env` contents:

   ```
   PRINTAGO_API_KEY=your_api_key_here
   PRINTAGO_STORE_ID=your_store_id_here
   ```

2. Start the daemon:

   ```sh
   docker compose up -d
   ```

The container will restart automatically unless explicitly stopped.

## Quick start with Docker

```sh
docker run -d --restart unless-stopped \
  -e PRINTAGO_API_KEY=your_api_key_here \
  -e PRINTAGO_STORE_ID=your_store_id_here \
  -p 8889:8889 \
  -v smart-queue:/data \
  bandesz/printago-buddy:latest
```

## Configuration

Run one daemon per store. Persist its writable state directory across upgrades. Compose mounts a named volume at `/data`. Local mise tasks use `.data/smart-queue.json`. A missing state file starts with Smart Queue off.

| Variable | Required | Description |
|---|---|---|
| `PRINTAGO_API_KEY` | yes | Printago API key |
| `PRINTAGO_STORE_ID` | yes | Printago store ID |
| `WEB_PORT` | no | Port for the web UI (default 8889) |
| `SMART_QUEUE_STATE_FILE` | no | Atomic JSON state file (default `/data/smart-queue.json`) |
| `HOME_ASSISTANT_URL` | no | Home Assistant base URL (`http` or `https`) for the printer plug WebSocket |
| `HOME_ASSISTANT_TOKEN` | no | Home Assistant long-lived access token for that WebSocket |

The process exits immediately on startup if either required variable is missing. An empty `HOME_ASSISTANT_URL` or an empty `HOME_ASSISTANT_TOKEN` leaves the printer page without plug buttons, and the daemon still starts.

## API key permissions

Use a store-scoped key with the permissions for the features you run. Preview also needs matching and settings reads.

| Permission | Why it is needed |
|---|---|
| `printer.view` | Read the list of printers and their filament slots |
| `printer.edit` | Write filament tags back to each printer |
| `material.view` | Resolve slot references to material names and variants |
| `queue.view` | Read jobs and matching diagnostics |
| `part.view` | Read per-part filament assignments |
| `queue.manage` | Pause, resume and cancel jobs |
| `queue.override` | Move a job to the front while off |
| `printer.ready` | Confirm printer readiness |
| `printer.control` | Send printer commands and change chamber lights |
| `settings.view`, `settings.edit` | Read store settings and change matching and merging |
| `job.edit.all` | Maintain job reservations and holds |

The [bundled spec](docs/printago-api-swagger.json) omits group matching, queue run and bulk job tags. Confirm access to these existing calls in a test store. See the [endpoint list](AGENTS.md#printago-api-calls--required-permissions).

The key is passed via the `PRINTAGO_API_KEY` environment variable (see [Configuration](#configuration)).

## Upgrade and rollback checklist

- Remove `QUEUE_POLL_INTERVAL`. Buddy ignores it, even if malformed. The half-life control and `POST /half-life` are retired. Existing files retain the switch, priority IDs and saved merging value. Buddy ignores legacy half-life data and drops it on the next normal save.
- Validate first with a separate test store, isolated printers and a fresh state directory. Leave Smart Queue off. Compare both previews, priority order, required plates and setup numbers. Check job lifecycle updates, disconnect warnings and recovery. Verify no new reservations or dispatch by Buddy. Account for filament writes even in preview.
- Only after preview passes, exercise enable, reservation, ready dispatch and disable cleanup in the test store. Confirm actual matching, merging and job tags in Printago.
- Before upgrading the target store, record those remote settings and reservations. Stop the old daemon, keep the previous image and back up its state file outside the mounted directory. Allow up to 60 seconds for shutdown. An enabled file resumes automation after sync. For a preview start, turn off while connected and verify cleanup before stopping and taking the backup.
- Before rollback, stop Buddy and save the current state separately. Check actual Printago matching, merging, active jobs, `buddy-hold` and `printer.id` against the backup. Resolve discrepancies before restoring the previous image and matching state file. A file restore cannot undo accepted commands. Verify settings, reservations and the queue again after restart.

## Development

**Prerequisites:** [mise](https://mise.jdx.dev/). It installs Go and golangci-lint, and loads `.env`.

```sh
mise dev     # run the server locally
mise build   # output: bin/printago-buddy
mise test
mise lint
```

## Releasing

```sh
mise release 1.2.3
```

This will:
1. Create and push a `v1.2.3` git tag.
2. Build Docker images tagged `1.2.3` and `latest`.
3. Push both images to Docker Hub.

## Project structure

```
cmd/printago-buddy/   entry point
internal/
  config/             environment variable loading
  printago/           REST client, shared store and reconciliation
  realtime/           Printago MQTT session
  smartqueue/         planner, scheduler and local switch state
  homeassistant/      printer plug session
  jobs/               cron job implementations
  web/                HTTP server and print queue UI
docs/                 Printago OpenAPI spec (reference only)
```

## License

[MIT](LICENSE)
