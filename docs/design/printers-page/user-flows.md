# User flows

The operator uses the printers page. The daemon has no login. `/` still opens `/queue`.

Block markup, on every flow that renders a printer:

- `#printer-{id}` is an `article` with class `printer status-{status}` and `data-status` of `offline`, `error`, `running`, `ready`, or `unmatched`.
- `.printer-name` is the printer name.
- `#ready-{id}` is a checkbox. It is checked when `confirmedReady` is true. It is disabled only when `data-status` is `running`.
- The article is 240×320 pixels. Its background is `#94a3b8` offline, `#2563eb` running, `#16a34a` ready, `#ea580c` unmatched, `#dc2626` error.

## Flow 1: Open the printers page
**Actor:** operator
**Precondition:** the daemon is running and at least one printer exists
**Steps:**
1. Open `/printers`, or click **Printers** (`#nav-printers`, the first nav link) → the URL stays `/printers`, `#nav-printers` is active, and the **Print Queue** link is second.
2. The page shows a heading `Printers` and `#printers`, a left-to-right wrap of the blocks, one per printer, ordered A–Z by name ignoring case, then by printer id.
3. The page does not show `#last-refresh`, and its script does not call `location.reload()`.
4. Updates after the first response are specified by a follow-up to [live-updates](../live-updates/), not by this design.
**Error paths:**
- Loading printers fails → Flow 9 step 2.
- The store has no printers → Flow 9 step 1.

## Flow 2: Printer running a job
**Actor:** operator
**Precondition:** the printer is online and its current job status is `printing`, `sending-to-printer`, or `paused`, and the latest telemetry event is absent or is not severity `error`
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="running"`.
2. The block shows `img.job-thumbnail` whose `src` is the job's `PreviewURI`. When that URI is empty, the block shows `.job-thumbnail-placeholder` and no `img`.
3. The block shows that job's filament chips with the same classes as the queue page (`.material-list`, `.filament-chip`, `.material-name`).
4. When the latest sample has a percent, `.progress` contains the whole-number percent (`42.5` → `43%`, clamped to `0%`–`100%`) and `.time-left` shows the remaining seconds as `1h 12m` (`4332`), `1h 0m` (`3600`), `1m` (`90`), `<1m` (`1`–`59`), or `0m` (`0` or negative).
5. When the sample has a percent and `timeRemaining` is null, `.progress` is present and `.time-left` is absent.
6. When the sample has no percent, `.progress` and `.time-left` are absent. The thumbnail and filaments stay.
7. `#ready-{id}` is disabled.
**Error paths:**
- Telemetry for this printer fails → Flow 9 step 4.

## Flow 3: Next job while smart queue is on
**Actor:** operator
**Precondition:** the plan is enabled, the printer is online, it has no current job, and the plan assigns it a pending job
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="ready"`.
2. The block shows that assigned job's thumbnail and filament chips.
3. `#ready-{id}` is enabled. It is checked when `confirmedReady` is true and unchecked when it is false. The colour stays ready in both cases.
**Error paths:**
- The plan is enabled and has no assignment for this printer → Flow 5.

## Flow 4: Next job while smart queue is off
**Actor:** operator
**Precondition:** the plan is missing or disabled. Two idle online printers can both run the earliest pending job.
**Steps:**
1. Open `/printers` → both printers have `data-status="ready"` and show that same job's thumbnail and filaments.
2. A job whose `printer.id` tag names one printer shows only on that printer. The other printer shows the next later job it can run, or Flow 5 when there is none.
3. A printer that only partly matches the job's filaments has `data-status="unmatched"`.
4. A job whose only failing tag comparison has key `build_plate_textured`, or whose only missing `user.tags` token is `build_plate_textured`, shows on that printer.
5. A job that requires `&=build_plate_textured,nozzle_0.4` does not show on a printer that lacks `nozzle_0.4`.
**Error paths:**
- Group matching or troubleshoot fails → `error-handling.md`. The idle printers render as Flow 5.

## Flow 5: No compatible job
**Actor:** operator
**Precondition:** the printer is online, it has no current job, and no pending job is allowed on it
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="unmatched"`.
2. The block shows `.printer-name` and the enabled `#ready-{id}`. It has no `.job-thumbnail`, no `.job-thumbnail-placeholder`, and no `.material-list`.

## Flow 6: Offline
**Actor:** operator
**Precondition:** `isOnline` is false
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="offline"`, including when `printingJobId` is set.
2. The block shows `.printer-name` and the enabled `#ready-{id}`. It has no thumbnail and no `.material-list`.

## Flow 7: Error
**Actor:** operator
**Precondition:** the printer is online, and its current job status is `failed` or the latest telemetry event has severity `error`
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="error"`.
2. The block shows the current job's thumbnail and filament chips.
3. `.error-overlay` covers the top of the thumbnail. Its text is the latest error event's message when that message is non-empty, otherwise the job's `errorMessage` when that is non-empty, otherwise `Error`.
4. A paused job whose latest event is not severity `error` stays on Flow 2.
5. `#ready-{id}` is enabled.
**Error paths:**
- Telemetry fails and the job status is `failed` → the block stays error. The overlay uses the job's `errorMessage` or `Error`. The banner is Flow 9 step 4.

## Flow 8: Ready toggle
**Actor:** operator
**Precondition:** on `/printers`, the printer's `data-status` is not `running`
**Steps:**
1. Activate `#ready-{id}` while it is unchecked → `POST /printers/ready` with `id` set to that printer id and `ready=on`. The browser lands on `/printers` and the checkbox is checked.
2. Activate it while it is checked → the same post with `ready=off`. The browser lands on `/printers` and the checkbox is unchecked. `data-status` is unchanged.
3. `#ready-{id}` on a running printer is disabled and does not submit.
4. Printago rejects the update → the browser lands on `/printers?error=Failed%20to%20update%20printer%20ready%3A%20...` and `.error` shows `Failed to update printer ready: ` plus the cause. The checkbox stays as it was before the post.
**Error paths:**
- `id` is not 24 lowercase alphanumeric characters → `303` to `/printers?error=invalid%20printer%20id`, and `.error` shows `invalid printer id`.
- `ready` is neither `on` nor `off` → `303` to `/printers?error=invalid%20ready%20value`, and `.error` shows `invalid ready value`.
- `GET /printers/ready` → `405` and the body `method not allowed`.

## Flow 9: Empty and load failure
**Actor:** operator
**Steps:**
1. The store has no printers → `#printers-empty` says `No printers.` and `#printers` has no `article.printer`.
2. Loading printers fails → `.error` shows `Failed to load printers: ` plus the cause, and there are no blocks.
3. Loading print jobs fails → `.error` shows `Failed to load print jobs: ` plus the cause. Offline printers stay `offline`. A printer with a non-empty `printingJobId` is `running` with no thumbnail, no filaments, and no `.progress`. Any other online printer is `unmatched` with no thumbnail.
4. Telemetry for one current job fails → `.error` shows `Failed to load print progress: ` plus the cause. That printer stays `running` when the job is not `failed` and the failure is the telemetry call. The thumbnail and filaments stay. `.progress` and `.time-left` are absent.
**Error paths:**
- Slots, materials, or variants fail → `.error` shows `Failed to load printer slots: `, `Failed to load materials: `, or `Failed to load material variants: ` plus the cause. There are no blocks.
