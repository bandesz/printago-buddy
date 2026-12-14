# User flows

The operator uses `/queue` and `/printers`. The daemon has no login. Existing socket, form, and row-diff behaviour stays. These flows replace the periodic REST refresh and the telemetry poll.

`#data-status` is empty or `Data is stale`.

## Flow 1: A live update while the broker is up

**Actor:** operator
**Precondition:** the snapshot has succeeded, `/queue` or `/printers` is open, `#live-status` is `Live`, and `#data-status` is empty.
**Steps:**
1. Printago publishes a printer, slot, material, variant, part-assignment, or print-job message → that row or block updates. The daemon does not GET that collection.
2. Several minutes pass with the broker still connected → `#data-status` stays empty. There is no GET for printers, slots, materials, variants, part assignments, active-job lists, or telemetry.
**Error paths:**
- The message omits `partBuild`, `buildThumbnailUri`, or `thumbnailUri` → the stored value stays. The chips and thumbnail stay on screen.

## Flow 2: Pending partBuild

**Actor:** operator
**Precondition:** a pending job is on `/queue` and the broker is connected.
**Steps:**
1. The minute pending-job read returns that job with a new `partBuild` → the row's filament chips and thumbnail update. The URL stays `/queue`.
2. A job that has left the pending list keeps the chips and thumbnail it had when it left. They change when a later message includes `partBuild`, or when the next connect snapshot does.
**Error paths:**
- The pending-job read fails → the previous rows stay. `#data-status` stays empty while the broker is connected. `.error` does not show a load failure.

## Flow 3: Progress and a failed job

**Actor:** operator
**Precondition:** `/printers` is open and the printer is online with a current job.
**Steps:**
1. A printer-stats message carries `data.print.percent` for that job → `.progress` and `.time-left` update from it. The daemon does not GET telemetry.
2. That stat has no percent → `.progress` and `.time-left` are absent.
3. A print-job message sets the job status to `failed` → the block is `data-status="error"`. `.error-overlay` is the job's `errorMessage` when that is non-empty, otherwise `Error`.
4. A printing or paused job stays `data-status="running"`. The overlay is absent.
**Error paths:**
- A failed job has an empty `errorMessage` → the overlay text is `Error`.

## Flow 4: Broker down, then back

**Actor:** operator
**Precondition:** a snapshot has succeeded and the page is showing it.
**Steps:**
1. The MQTT connection drops → the last rows and blocks stay. `#data-status` stays empty. `#live-status` stays whatever the browser socket last set.
2. The broker is still down one minute after that drop, and no snapshot has finished since → `#data-status` reads `Data is stale`. The rows stay. An age of exactly one minute leaves the line empty.
3. The session reconnects, buffers, reads printers, slots, materials, variants, pending jobs, active jobs, and part assignments once, skips telemetry, then applies the buffer. A successful snapshot clears `#data-status`.
**Error paths:**
- The reconnect snapshot fails for a collection that already has rows → those rows stay. The broker is connected, so `#data-status` stays empty.
- No snapshot has ever succeeded → the existing `Failed to load…` line shows, and `#data-status` stays empty.
- A snapshot that is still running one minute after the drop → `#data-status` reads `Data is stale` until that snapshot commits.

## Flow 5: Cold start

**Actor:** operator
**Precondition:** the daemon has just started and the broker is not connected yet.
**Steps:**
1. Open `/queue` or `/printers` before the snapshot finishes → the existing not-loaded state shows, and `#data-status` is empty.
2. The session connects and the snapshot succeeds → the page shows that snapshot, including active jobs and their `partBuild`. `#data-status` is empty. The snapshot does not GET telemetry.
**Error paths:**
- The snapshot fails before any gating collection has succeeded → `Failed to load…` shows, and `#data-status` stays empty.
