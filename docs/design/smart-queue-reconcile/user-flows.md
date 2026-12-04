# User flows

This file is the behaviour contract for smart-queue reconcile. It replaces the turn-on, turn-off, and tag-write steps in [smart-queue](../smart-queue/user-flows.md). Assignment cell text, prioritize, and the cached plan otherwise stay as that design describes.

A managed job is a pending job with no `parentJobId`. Merged-plate children are shown and left out of tag writes.

## Flow 1: Turn smart queue off
**Actor:** operator
**Precondition:** The switch is on. Some managed jobs still have `buddy-hold` or `printer.id`. `/queue` is open.
**Steps:**
1. Click `Smart queue: On` → the browser asks `Turn off smart queue? Printago automatic matching turns back on now. Printer assignments and park tags clear in the background.`
2. Confirm → Buddy saves the switch as off and restores automatic matching and plate merging in that request. The button reads `Smart queue: Off`. Best-matching printers and Prioritize are shown. The assignment column keeps the plan already on the page. With `X-Buddy-Inline: 1` the URL stays `/queue` and the response is `204`. Without that header the browser loads `/queue` again (`303`).
3. The background pass removes `buddy-hold` and `printer.id`. Printago can start a job whose tags are already clear. A job still tagged stays constrained until that pass reaches it.

**Error paths:**
- Cancel the confirm → the button stays `Smart queue: On`. Printago is unchanged.
- The state file cannot be saved → the button stays `Smart queue: On`. `.error` shows `Smart queue update failed: ` plus the cause. Matching stays off.
- The state file is saved and the settings call fails → the button stays `Smart queue: Off`. `.error` shows `Smart queue update failed: ` plus the cause. The next poll retries the settings call.

## Flow 2: Background tag cleanup
**Actor:** operator
**Precondition:** The switch is already off or on. Managed jobs differ from that choice.
**Steps:**
1. Leave `/queue` open. The button stays on the saved choice. There is no separate "cleaning up" label.
2. The pass compares the jobs Buddy already has with the tags that choice requires. It sends every `buddy-hold` change through `PATCH /v1/print-jobs/tags`. Each request has at most 500 jobs. Jobs that need `add: ["buddy-hold"]` go in those requests. Jobs that need `remove: ["buddy-hold"]` go in their own requests. Other user tags stay. Then it sets or clears `printer.id` with one `PATCH /v1/print-jobs/{id}` per job that still differs.
3. While the switch is on, a ready printer starts only after every managed job's tags match the plan. The assignment cells keep the last published plan until that pass finishes.
4. After the jobs match and the last pass had no tag error, `.error` is empty.

**Error paths:**
- A tag call returns 429 → that pass stops. No further tag write until the backoff has elapsed: 1s, then 2s, 4s, 8s, 16s, then 60s, and 60s again until a tag write succeeds. `.error` shows `Smart queue update failed: ` plus the cause. The button stays on the saved choice. The next pass continues from the tags Printago has.
- A batch returns 409 → that batch changed nothing. The pass splits that list in half and retries the halves. `.error` shows the cause until a later pass finishes cleanly. A single-id 409 is left for the next pass.
- A batch or pin call returns 400 → that call changed nothing. The pass stops. `.error` shows the cause. The button stays on the saved choice. The next pass tries again.
- A managed job has a `user.tags` value Buddy cannot parse → that job is left out. `.error` names its id. The pass still updates the other jobs. The queue does not run and a new on-plan is not published while that job remains.
- Group matching fails while the switch is on → no tag write on that pass, the assignment column stays, and `.error` shows the poll error. While the switch is off, `buddy-hold` removal and `printer.id` clearing still run.

## Flow 3: Turn smart queue on
**Actor:** operator
**Precondition:** The switch is off. `/queue` shows best-matching printers.
**Steps:**
1. Click `Smart queue: Off` → the browser asks `Turn on smart queue? Printago stops automatic matching now. Buddy assigns jobs in the background, and a printer starts only after those assignments are saved.`
2. Confirm → Buddy saves the switch as on, pauses automatic matching, and turns automatic plate merging off. The button reads `Smart queue: On`. Best-matching printers is gone. Prioritize remains. The assignment column keeps the plan already on the page.
3. The background pass adds `buddy-hold` to unassigned jobs, removes it from assigned jobs, and sets `printer.id`. A ready printer starts only after the tags match the plan.

**Error paths:**
- Cancel the confirm → the button stays `Smart queue: Off`. Printago is unchanged.
- The state file cannot be saved → the button stays `Smart queue: Off`. `.error` shows `Smart queue update failed: ` plus the cause.
- The state file is saved and the settings call fails → the button stays `Smart queue: On`. `.error` shows the cause. The next poll retries the pause. No tag write runs while the pause has not succeeded.

## Flow 4: Restart, and switching again during cleanup
**Actor:** operator
**Precondition:** A cleanup is still in progress, or Buddy was stopped after the switch was saved and before the settings call finished.
**Steps:**
1. Stop Buddy and start it again → the button shows the saved choice. The first poll retries the settings call for that choice, then reconciles tags from the jobs as they are.
2. Turn the switch the other way while a pass is still writing → the button follows the new choice immediately and the settings call matches that choice. The pass already in flight finishes its current Printago call. The next pass writes tags for the new choice.

**Error paths:**
- The first poll after restart cannot reach Printago → the button stays on the saved choice. `.error` shows the poll error. Tags and matching stay as Printago last had them until a poll succeeds.
