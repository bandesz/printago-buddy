# User flows

The operator uses the printers page. The daemon has no login. `/` still opens `/queue`.

Block markup, on every flow that renders a printer:

- `#printer-{id}` is an `article` with class `printer status-{status}` and `data-status` of `offline`, `error`, `running`, `ready`, or `unmatched`.
- `.printer-name` is the printer name.
- `#ready-{id}` is a checkbox. It is checked when `confirmedReady` is true. It is disabled only when `data-status` is `running`.
- The article is 240×320 pixels, white, with a light border. A 6px bar across the top is `#94a3b8` offline, `#2563eb` running, `#16a34a` ready, `#ea580c` unmatched, `#dc2626` error. The name is dark.

`#live-status` and `#data-status` sit outside `#printers-live`. `#printers-live` contains `.error` when a banner is showing, then either `#printers-empty` or `#printers`.

## Flow 1: Open the printers page
**Actor:** operator
**Precondition:** the daemon is running and the store has at least one printer
**Steps:**
1. Open `/printers`, or click **Printers** (`#nav-printers`, the first nav link) → the URL stays `/printers`, `#nav-printers` is active, and the **Print Queue** link is second.
2. The page shows a heading `Printers`, `#live-status` reading `Connecting…`, and `#data-status` with the store's current text (empty or `Data is stale`).
3. `#printers-live` shows `#printers`, a left-to-right wrap of the blocks, one per printer, ordered A–Z by name ignoring case, then by printer id.
4. The script does not call `location.reload()`. The socket URL is `/live?page=printers`.
5. The socket connects → the first frame is a `snapshot` of `#printers-live`, the next frame is `data-status`, and `#live-status` reads `Live`. The document does not reload.
**Error paths:**
- The socket never connects → the first paint stays, and `#live-status` stays `Connecting…`.
- Loading printers has never succeeded → Flow 9 step 2.
- The store has no printers → Flow 9 step 1.

## Flow 2: Printer running a job
**Actor:** operator
**Precondition:** the printer is online and its current job status is `printing`, `sending-to-printer`, or `paused`, and the cached telemetry event is absent or is not severity `error`
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="running"`.
2. The block shows `img.job-thumbnail` whose `src` is the job's `PreviewURI`. When that URI is empty, the block shows `.job-thumbnail-placeholder` and no `img`.
3. The block shows that job's filament chips with the same classes as the queue page (`.material-list`, `.filament-chip`, `.material-name`).
4. When the printer-stat for this printer has `printJobId` equal to the current job and a percent, `.progress` contains that whole-number percent (`8` → `8%`, clamped to `0%`–`100%`) and `.time-left` shows `timeRemaining` minutes as `1h 58m` (`118`), `1h 35m` (`95`), `1m` (`1`), or `0m` (`0`). The bar fill is that same percent. When that stat has no percent, the cached telemetry sample is used instead: `42.5` → `43%`, and its `timeRemaining` is seconds (`4332` → `1h 12m`, `3600` → `1h 0m`, `90` → `1m`, `1`–`59` → `<1m`, `0` or negative → `0m`).
5. When the sample has a percent and `timeRemaining` is null, `.progress` is present and `.time-left` is absent.
6. When the cache has no sample, or the sample has no percent, `.progress` and `.time-left` are absent. The thumbnail and filaments stay. There is no telemetry banner.
7. `#ready-{id}` is disabled.
**Error paths:**
- The active job body is missing → Flow 9 step 3 for this printer.

## Flow 3: Next job while smart queue is on
**Actor:** operator
**Precondition:** the plan is enabled, the printer is online, it has no current job, and the plan assigns it a pending job
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="ready"`.
2. The block shows that assigned job's thumbnail and filament chips.
3. `#ready-{id}` is enabled. It is checked when `confirmedReady` is true and unchecked when it is false. The colour stays ready in both cases.
**Error paths:**
- The plan is enabled and has no assignment for this printer → Flow 5.
- This request does not call group matching.

## Flow 4: Next job while smart queue is off
**Actor:** operator
**Precondition:** the plan is missing or disabled. Two idle online printers can both run the earliest pending job.
**Steps:**
1. Open `/printers` → both printers have `data-status="ready"` and show that same job's thumbnail and filaments.
2. A job whose `printer.id` tag names one printer shows only on that printer. The other printer shows the next later job it can run, or Flow 5 when there is none.
3. A printer that only partly matches the job's filaments has `data-status="unmatched"`.
4. A job whose only failing tag comparison has key `build_plate_textured`, or whose only missing `user.tags` token is `build_plate_textured`, shows on that printer.
5. A job that requires `&=build_plate_textured|nozzle_0.4` does not show on a printer that lacks `nozzle_0.4`.
6. A second rebuild with the same match key does not call group matching again. The blocks stay as they were.
**Error paths:**
- Group matching or troubleshoot fails → `.error` shows `Failed to match print jobs: ` plus the cause. The idle printers render as Flow 5. A later rebuild with the same match key does not call matching again and keeps that banner.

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
**Precondition:** the printer is online, and its current job status is `failed` or the cached telemetry event has severity `error`
**Steps:**
1. Open `/printers` → `#printer-{id}` has `data-status="error"`.
2. The block shows the current job's thumbnail and filament chips.
3. `.error-overlay` covers the top of the thumbnail. Its text is the latest error event's message when that message is non-empty, otherwise the job's `errorMessage` when that is non-empty, otherwise `Error`.
4. A paused job whose latest cached event is not severity `error` stays on Flow 2.
5. `#ready-{id}` is enabled.
**Error paths:**
- The cache has no event and the job status is `failed` → the block stays error. The overlay uses the job's `errorMessage` or `Error`.

## Flow 8: Ready toggle
**Actor:** operator
**Precondition:** on `/printers`, the printer's `data-status` is not `running`
**Steps:**
1. Activate `#ready-{id}` while it is unchecked → the script `POST`s `/printers/ready` with `X-Buddy-Inline: 1`, `id` set to that printer id, and `ready=on`. The response is `204`. The URL stays `/printers`.
2. The next socket frame shows `#ready-{id}` checked. `data-status` is unchanged.
3. Activate it while it is checked → the same post with `ready=off`, response `204`. The next frame shows the checkbox unchecked. `data-status` is unchanged.
4. A printer refresh that still has the old `confirmedReady` does not flip the checkbox back. A later printer payload whose `confirmedReady` equals the posted value clears that hold. Later payloads then apply as stored.
5. `#ready-{id}` on a running printer is disabled and does not submit.
6. Printago rejects the update → the response is `422` and the body is `Failed to update printer ready: ` plus the cause. `.error` shows that text. The URL stays `/printers`. The checkbox stays as it was.
**Error paths:**
- `id` is not 24 lowercase alphanumeric characters, with the inline header → `422` and the body `invalid printer id`. `.error` shows `invalid printer id`. The blocks stay.
- `ready` is neither `on` nor `off`, with the inline header → `422` and the body `invalid ready value`. `.error` shows `invalid ready value`.
- The same rejections without the header → `303` to `/printers?error=` with that text, and the following page shows it in `.error`.
- A success without the header → `303` to `/printers`.
- `GET /printers/ready` → `405` and the body `method not allowed`.
- An action error stays in `.error` across later block upserts. A snapshot whose server banner is non-empty replaces it. A snapshot with no server banner puts the action error back. A later `204` clears it.

## Flow 9: Empty and first load failure
**Actor:** operator
**Steps:**
1. The store has loaded printers and the list is empty → `#printers-empty` says `No printers.` and there is no `article.printer`.
2. Printers have never loaded → `.error` shows `Failed to load printers: ` plus the cause, and there are no blocks.
3. Pending jobs or active jobs have never loaded, and printers have loaded → `.error` shows `Failed to load print jobs: ` plus the cause. Offline printers stay `offline`. A printer with a non-empty `printingJobId` is `running` with no thumbnail, no filaments, and no `.progress`. Any other online printer is `unmatched` with no thumbnail.
4. The telemetry cache has no sample for a running job → there is no added banner. The thumbnail and filaments stay. `.progress` and `.time-left` are absent.
5. A later snapshot whose load succeeded → the load banner clears and the blocks follow Flows 2–7.
**Error paths:**
- Slots, materials, or variants have never loaded → `.error` shows the first of `Failed to load printer slots: `, `Failed to load materials: `, or `Failed to load material variants: ` plus the cause. There are no blocks. The view stops at that first error.
- A previous printers view exists and a getter then returns an error → the blocks stay as last painted and `.error` shows that one line.
- A refresh that fails after a collection has succeeded does not take steps 2 or 3. The getters return the last copy and Flow 11 applies.

## Flow 10: A block changes while the page is open
**Actor:** operator
**Precondition:** `#live-status` is `Live`
**Steps:**
1. A printer entity sets `isOnline` false → that `#printer-{id}` becomes Flow 6. Other blocks and the scroll position stay.
2. The plan assigns a pending job to an idle online printer → that block becomes Flow 3 and shows that job. The document does not reload.
3. `printingJobId` points at a job whose status is `printing` → that block becomes Flow 2. `.progress` appears only after the telemetry cache has a percent, which can lag until the one-minute refresh.
4. Printago deletes a printer → the frame removes `#printer-{id}`.
5. Printago adds a printer → a frame inserts `#printer-{id}` in name order.
**Error paths:**
- The plan has an error and is still enabled → `.error` shows that error. Assignments stay on that plan's rows.

## Flow 11: Stale store
**Actor:** operator
**Precondition:** `/printers` is open and the store has loaded the collections the queue stale line already requires
**Steps:**
1. A printers, slots, pending-job, or part-assignment clock is older than one minute, or a materials or variants clock is older than five minutes → `#data-status` reads `Data is stale`. The blocks stay. `#live-status` stays `Live`.
2. After the first successful active-job refresh, that clock older than one minute does the same.
3. A later refresh that leaves every counted clock inside its interval → `#data-status` is empty. Blocks that changed are updated.
**Error paths:**
- Telemetry older than one minute, with every other clock fresh → `#data-status` stays empty.

## Flow 12: The socket drops
**Actor:** operator
**Precondition:** `/printers` was `Live`, then the socket closes
**Steps:**
1. The socket closes → `#live-status` reads `Reconnecting…`. The blocks stay as last painted.
2. The socket connects again → a `snapshot` replaces `#printers-live` with the current blocks and server banner. `#live-status` reads `Live`.
3. When that snapshot has no server banner, an action error from Flow 8 is put back into `#printers-live`.
