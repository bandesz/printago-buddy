# User flows

The operator uses `/printers`. The daemon has no login. Card size, `data-status`, the top bar, the ready checkbox, progress, and time left stay as [printers-page](../printers-page/user-flows.md) defines them.

`#printer-panel` is outside `#printers-live`. It contains `#printer-panel-backdrop`, `#printer-panel-close`, `#printer-panel-error`, and `#printer-panel-body`. It is hidden until a card is opened.

## Flow 1: Status badge
**Actor:** operator
**Precondition:** `/printers` is showing at least one printer card
**Steps:**
1. Look at `#printer-{id}` → `.printer-head` contains `.printer-name` and `.status-badge`. The name is one line. The badge sits to the left of `#ready-{id}`.
2. The badge reads **Offline**, **Error**, **Printing** (job status `printing`), **Paused** (job status `paused`), **Sending** (job status `sending-to-printer`), **Ready**, or **Unmatched**.
3. `data-status` is still `offline`, `error`, `running`, `ready`, or `unmatched`. Printing, Paused, and Sending are all `data-status="running"`. The top bar for those three stays `#2563eb`.
**Error paths:**
- The active job body is missing and the degraded block is `running` → the badge reads **Running**.

## Flow 2: Error on the thumbnail
**Actor:** operator
**Precondition:** the card is `data-status="error"`, as in printers-page Flow 7
**Steps:**
1. `.error-overlay` is on the bottom of the thumbnail. Its text is the latest error event's message when that message is non-empty, otherwise the job's `errorMessage` when that is non-empty, otherwise `Error`.
2. The overlay shows at most two lines, then an ellipsis. Its `title` is the full message.
**Error paths:**
- The cache has no event and the job status is `failed` → the overlay uses the job's `errorMessage` or `Error`, and the `title` matches that text.

## Flow 3: Open a printer
**Actor:** operator
**Precondition:** on `/printers`
**Steps:**
1. Click the card outside `input`, `button`, `a`, and `form` → `#printer-panel` is visible, the URL stays `/printers`, and `#printer-panel-body` is the contents of `<template id="panel-{id}">`.
2. The body shows the printer name (`#printer-panel-title`) and `.status-badge` with the same word as the card.
3. When the latest printer stat has at least one heater, `#panel-temps` lists `.panel-temp` rows. A nozzle row reads `Nozzle 210° / 220°`, `Nozzle 210°`, or `Nozzle — / 220°`. Bed and chamber use those labels. A second nozzle reads `Nozzle 2`. A heater with neither value is absent. When no heater has a value, `#panel-temps` is absent.
4. **Printing, Paused, or Sending:** `#panel-job-name` is the part name, else the label, else `Print job`. The body also shows that job's thumbnail, filaments, `.progress`, and `.time-left`, using the same rules as the card.
5. **Error:** `#panel-job-name`, thumbnail, filaments, and `#panel-job-error` with the full overlay message. No `.progress` and no `.time-left`.
6. **Ready:** `#panel-job-name`, thumbnail, and filaments for the next job. No `.progress` and no `.time-left`.
7. **Unmatched or Offline:** no `#panel-job-name`, no thumbnail, and no filaments.
8. Click `#printer-panel-close`, click `#printer-panel-backdrop`, or press Escape → the panel is hidden. The URL stays `/printers`.
9. A live snapshot while the panel is open replaces `#printer-panel-body` from the new template for that printer. `#printer-panel-error` is unchanged. When that template is gone, the panel hides and the error text is cleared.
10. Click `#ready-{id}` → the panel stays hidden and the ready post behaves as printers-page Flow 8.
**Error paths:**
- The snapshot replaces the live region while the panel is closed → the panel stays hidden.

## Flow 4: Pause the current job
**Actor:** operator
**Precondition:** the panel is open and the badge is Printing or Sending
**Steps:**
1. The body shows `#pause-print` enabled, `#resume-print` disabled, and `#stop-print` enabled. `#stop-print` is in a form whose `onsubmit` is `return confirm('Cancel this job?')`. The pause form has no confirm. The pause and resume forms post the current job id.
2. Activate `#pause-print` → the script `POST`s `/printers/jobs/pause` with `X-Buddy-Inline: 1` and `id` set to that job id. The response is `204`. The URL stays `/printers`. `#printer-panel-error` is empty.
3. The next snapshot shows the badge **Paused**, `#pause-print` disabled, and `#resume-print` enabled.
**Error paths:**
- Printago rejects the pause → the response is `422`, the body is `Failed to pause print: ` plus the cause, that text is `#printer-panel-error`, and the badge stays Printing or Sending.

## Flow 5: Resume the current job
**Actor:** operator
**Precondition:** the panel is open and the badge is Paused
**Steps:**
1. `#resume-print` is enabled and `#pause-print` is disabled. `#stop-print` is enabled.
2. Activate `#resume-print` → `POST /printers/jobs/resume` with that job id. The response is `204`. `#printer-panel-error` is empty.
3. The next snapshot shows the badge **Printing**, `#pause-print` enabled, and `#resume-print` disabled.
**Error paths:**
- Printago rejects the resume → `#printer-panel-error` reads `Failed to resume print: ` plus the cause. The badge stays Paused.

## Flow 6: Stop the current job
**Actor:** operator
**Precondition:** the panel is open and the card has a current job, including when the badge is Error
**Steps:**
1. When the badge is Error, `#pause-print` and `#resume-print` are disabled and `#stop-print` is enabled.
2. Activate `#stop-print` and dismiss `Cancel this job?` → no request is sent. The panel stays as it was.
3. Activate `#stop-print` and accept the confirm → `POST /printers/jobs/cancel` with that job id. The response is `204`. `#printer-panel-error` is empty.
4. The next snapshot shows the printer's new badge. The panel stays open on that printer.
**Error paths:**
- Printago rejects the cancel → `#printer-panel-error` reads `Failed to cancel print: ` plus the cause. The job section stays.

## Flow 7: Printer commands when there is no current job
**Actor:** operator
**Precondition:** the panel is open and the badge is Ready, Unmatched, or Offline
**Steps:**
1. `#pause-print`, `#resume-print`, and `#stop-print` are all enabled. Their forms post `/printers/command` with that printer id and `command` of `pause`, `resume`, or `stop`. `#stop-print` asks `Stop the printer?`. Pause and Resume ask nothing.
2. There is no form whose action is `/printers/jobs/pause`, `/printers/jobs/resume`, or `/printers/jobs/cancel`.
3. Activate Pause → `POST /printers/command` returns `204`. The panel stays open. The badge stays Ready, Unmatched, or Offline.
4. Resume does the same with `command=resume`.
5. Activate Stop and accept `Stop the printer?` → `command=stop` returns `204`. The panel stays open.
6. Dismiss `Stop the printer?` → no request is sent.
**Error paths:**
- Printago rejects the command → `#printer-panel-error` reads `Failed to pause printer: `, `Failed to resume printer: `, or `Failed to stop printer: `, plus the cause.

## Flow 8: Chamber light
**Actor:** operator
**Precondition:** the panel is open for any badge
**Steps:**
1. `#light-chamber` is a checkbox labelled Chamber. It is checked when the latest stat's chamber light is `on`. It is unchecked when that value is `off`, any other string, or missing.
2. Turn it on → `POST /printers/light` with that printer id, `light=chamber`, and `state=on`. The response is `204`. The checkbox stays checked.
3. A later stat that still says `off` leaves the checkbox checked. A later stat that says `on` keeps it checked, and a stat after that is free to change it.
4. Turn it off → the same post with `state=off`. The checkbox stays unchecked until a later stat says `off`, and only a stat after that echo can check it again.
**Error paths:**
- Printago rejects the post → the response is `422`, the body is `Failed to set chamber light: ` plus the cause, that text is `#printer-panel-error`, and the checkbox returns to the state it had before the click.
