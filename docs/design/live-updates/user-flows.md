# User flows

The operator uses `/queue`. The daemon has no login. `/` still opens `/queue`.

`#queue-live` contains `.error` when a banner is showing, then `#smart-queue-toggle`, then either the jobs table or `No pending print jobs.` `#half-life-input` and `#live-status` sit outside `#queue-live`. Each job row is `<tr id="job-{id}">`.

## Flow 1: Open the queue
**Actor:** operator
**Precondition:** Buddy is running and at least one visible pending job exists
**Steps:**
1. Open `/queue` → the URL stays `/queue`. The heading is `Print Queue`. `#live-status` reads `Connecting…`. The table is already filled from that response, including `Calculating…` when no plan exists yet.
2. The socket connects → `#live-status` reads `Live`. Each row's assignment matches the current plan. The document does not reload.
**Error paths:**
- The socket never connects → the table from step 1 stays, and `#live-status` stays `Connecting…`.

## Flow 2: The queue changes while the page is open
**Actor:** operator
**Precondition:** `#live-status` is `Live` and a plan is cached
**Steps:**
1. A new visible pending job arrives → `#job-{id}` appears in queue order. Other rows, the page scroll position, and the half-life text stay.
2. That job's assignment becomes a printer name, `Waiting for a printer`, `No compatible printer`, `Part of a merged plate`, or `Unreadable job age` → that row's assignment cell updates.
3. When the new job takes a printer from an older job, the older row's assignment becomes `Waiting for a printer`.
4. With smart queue off, a change to loaded filament updates the best-matching printers cell on the affected rows.
5. Printago no longer lists the job as visible pending → `#job-{id}` is removed.
**Error paths:**
- The plan has an error → `.error` shows that error. Assignments stay on the last plan whose reservations were fully written.

## Flow 3: Prioritize
**Actor:** operator
**Precondition:** `/queue` shows a managed pending job that is not yet prioritized
**Steps:**
1. Click **Prioritize** on `#job-{id}` → there is no confirm. The URL stays `/queue`.
2. The row moves within its lane under the existing prioritize rules. A low-priority job stays in the low-priority section.
3. Click **Prioritize** on that same job again → the row stays where it is.
**Error paths:**
- The state file cannot be saved, or, with smart queue off, move-to-front fails → `.error` shows `Failed to prioritize job: ` plus the cause. The row does not move.
- The id is invalid → `.error` shows `invalid job id`. The table stays.
- An action error stays in `.error` across later row updates. A later plan or load error replaces it. A later successful action clears it.

## Flow 4: Cancel
**Actor:** operator
**Precondition:** `/queue` shows `#job-{id}`
**Steps:**
1. Click **Cancel** → the browser asks `Cancel this job?`
2. Confirm → `#job-{id}` disappears on this page and on any other open `/queue`. The URL stays `/queue`.
3. Dismiss the confirm → the row stays and Printago is unchanged.
**Error paths:**
- Printago rejects the cancel → `.error` shows `Failed to cancel job: ` plus the cause. The row stays.
- The id is invalid → `.error` shows `invalid job id`. The row stays.

## Flow 5: Turn smart queue on
**Actor:** operator
**Precondition:** the control reads `Smart queue: Off`, and the best-matching column is visible
**Steps:**
1. Click the control → the browser asks `Turn on smart queue? Printago will stop automatic matching, and Buddy will choose which job each printer runs.`
2. Confirm → the URL stays `/queue`. The control reads `Smart queue: On`. The best-matching column is gone. **Prioritize** remains. Each managed job shows its assignment.
**Error paths:**
- Dismiss the confirm → the control stays `Smart queue: Off` and Printago is unchanged.
- Enable fails before the state file is saved → the control stays `Smart queue: Off` and `.error` shows `Smart queue update failed: ` plus the cause.
- The state file says on and the Printago update fails → the control stays `Smart queue: On`, `.error` shows `Smart queue update failed: ` plus the cause, and a later poll retries.

## Flow 6: Turn smart queue off
**Actor:** operator
**Precondition:** the control reads `Smart queue: On`
**Steps:**
1. Click the control → the browser asks `Turn off smart queue? This removes printer assignments and park tags and turns Printago automatic matching back on.`
2. Confirm → the URL stays `/queue`. The control reads `Smart queue: Off`. The best-matching column and **Prioritize** are shown. The assignment column still shows the cached plan.
**Error paths:**
- Dismiss the confirm → the control stays `Smart queue: On` and reservations stay.
- Cleanup fails → the control stays `Smart queue: On` and `.error` shows `Smart queue update failed: ` plus the cause.

## Flow 7: Half-life
**Actor:** operator
**Precondition:** `/queue` is open
**Steps:**
1. Type a new half-life and click **Save** → the URL stays `/queue`. `#half-life-input` shows the saved value.
2. Type in `#half-life-input` without saving → a row update does not change that text.
**Error paths:**
- The value is invalid, for example `abc` → `.error` shows `Invalid half-life: abc`. `#half-life-input` still shows `abc`.

## Flow 8: The socket drops, including when the iPad resumes Safari
**Actor:** operator
**Precondition:** `/queue` was `Live`, then the socket closes
**Steps:**
1. The socket closes → `#live-status` reads `Reconnecting…`. The table stays as last painted.
2. The socket connects again → `#queue-live` is replaced with the current jobs, assignments, and server banner. `#live-status` reads `Live`. An unsaved `#half-life-input` value stays.

## Flow 9: Empty queue
**Actor:** operator
**Precondition:** no visible pending jobs
**Steps:**
1. Open `/queue`, or remove the last job while it is open → the page shows `No pending print jobs.` and no table. `#live-status` is `Live` once the socket is up.

## Flow 10: The first load fails
**Actor:** operator
**Precondition:** Buddy cannot read print jobs
**Steps:**
1. Open `/queue` → `.error` shows `Failed to load print jobs: ` plus the cause. There is no table.
2. A later snapshot succeeds → the banner clears and the table appears.
**Error paths:**
- Printers, slots, materials, or variants fail to load → the same early return as today: one `.error` line naming that failure, and no table, until a later snapshot succeeds.
