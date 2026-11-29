# User flows

The operator uses `/queue`. The daemon has no login. Existing live-updates flows for the socket, the forms, row diff, and the load-error banner stay. These flows add the store and `#data-status`.

`#data-status` sits immediately after `#live-status`, outside `#queue-live`. Its text is empty or `Data is stale`.

## Flow 1: Open the queue with fresh data
**Actor:** operator
**Precondition:** the store has finished one successful REST snapshot. At least one visible pending job exists. Every stale clock is inside its interval.
**Steps:**
1. Open `/queue` → the URL stays `/queue`. The table is filled. `#live-status` reads `Connecting…`. `#data-status` is empty.
2. The browser socket connects → `#live-status` reads `Live`. `#data-status` stays empty.
**Error paths:**
- The socket never connects → the table from step 1 stays, `#live-status` stays `Connecting…`, and `#data-status` stays empty.

## Flow 2: A print job changes on MQTT
**Actor:** operator
**Precondition:** `#live-status` is `Live` and `#data-status` is empty. The job row is on the page.
**Steps:**
1. Printago publishes an INSERT or UPDATE whose `entities` map includes that job → `#job-{id}` is added or updated in queue order. Scroll position and the half-life text stay. `#data-status` stays empty.
2. The job's filament list and preview stay as they were until the next successful print-job REST read. These messages have no `partBuild`.
**Error paths:**
- The message's `action` is DELETE for that id → `#job-{id}` is removed. No other row is removed.

## Flow 3: The broker connection drops
**Actor:** operator
**Precondition:** the table is showing a successful snapshot.
**Steps:**
1. The MQTT connection drops → the table stays. Apply pauses. `#live-status` stays whatever the browser socket last set.
2. The session connects again, buffers messages that arrive during the REST snapshot, writes the snapshot, then applies that buffer → the rows match the snapshot plus those messages. `#data-status` stays empty when the snapshot succeeds.
**Error paths:**
- The REST snapshot fails for a collection that already has rows → those rows stay. `#data-status` stays empty until that collection is older than its interval.

## Flow 4: Cached data becomes stale
**Actor:** operator
**Precondition:** the table is showing the last successful data. A later background refresh fails.
**Steps:**
1. The refresh fails → the same rows stay. `.error` does not show `Failed to load…`.
2. Printers, slots, or part assignments are older than 1 minute, materials or variants are older than 5 minutes, or the print-job `partBuild` read is older than 1 minute → `#data-status` reads `Data is stale`. The table stays. `#live-status` stays unchanged.
3. The next successful refresh of that collection → `#data-status` is empty again.
**Error paths:**
- No snapshot has ever succeeded → `.error` shows the existing `Failed to load…` line and there is no table. `#data-status` stays empty.

## Flow 5: No pending jobs
**Actor:** operator
**Precondition:** a snapshot succeeded and the store has no visible pending jobs.
**Steps:**
1. Open `/queue` → the page shows `No pending print jobs.` `#data-status` is empty.
2. That snapshot's printers or materials then age past their interval without a successful refresh → the empty state stays and `#data-status` reads `Data is stale`.
