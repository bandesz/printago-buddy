# Tasks

UI and its flow tests ship in the same batch. There is no browser runner. HTTP tests use `httptest`. The live script is exercised with `github.com/dop251/goja`, the same way as `TestPrintersLiveScript`.

| Flow | Test |
|---|---|
| Flow 1 | `TestBadgeText`, `TestPrintersPageBadge` |
| Flow 2 | `TestPrintersPageErrorOverlay` |
| Flow 3 | `TestPrintersPagePanel`, `TestPrintersPanelScript` |
| Flow 4 | `TestPrintersPauseJob`, `TestPrintersPauseJobRejected` |
| Flow 5 | `TestPrintersResumeJob`, `TestPrintersResumeJobRejected` |
| Flow 6 | `TestPrintersCancelFromPanel`, `TestPrintersCancelFromPanelRejected`, confirm covered by `TestPrintersPanelScript` |
| Flow 7 | `TestPrintersCommand`, `TestPrintersCommandRejected`, confirm covered by `TestPrintersPanelScript` |
| Flow 8 | `TestPrintersChamberLight`, `TestPrintersChamberLightRejected`, `TestPrintersChamberLightHold` |
| Temperature parse and the 5 second notify | `TestParsePrinterStatTemperatures`, `TestPrinterStatNotifyInterval` |
| Job status hold | `TestStorePausePrintJobHold` |

`TestPrintersPauseJobRejected`, `TestPrintersResumeJobRejected`, `TestPrintersCancelFromPanelRejected`, `TestPrintersCommandRejected`, and `TestPrintersChamberLightRejected` are subtests of the parent test (`printago error`, `invalid id`, `invalid command`, `invalid light`, `invalid light state`, `rejected`), not separate functions.

## Batch 1: Badge and error line
**Status:** done
**Scope:** Badge text on every card. Error overlay moves to the bottom of the thumbnail. Excludes: the panel, posts, temperatures.

### Task 1.1: Badge words
**Status:** done — `5493531`
- Files: Modify `internal/web/printers_status.go`, Test `internal/web/printers_status_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -run 'TestBadgeText$' -count=1`
- Acceptance: `BadgeText("offline", "")` is `Offline`. `BadgeText("error", "paused")` is `Error`. `BadgeText("running", "printing")` is `Printing`. `BadgeText("running", "paused")` is `Paused`. `BadgeText("running", "sending-to-printer")` is `Sending`. `BadgeText("running", "")` is `Running`. `BadgeText("ready", "")` is `Ready`. `BadgeText("unmatched", "")` is `Unmatched`.
- Out of scope: template, overlay CSS

### Task 1.2: Badge on the card
**Status:** done — `2d2253a`
- Files: Modify `internal/web/templates/printers.html`, `internal/web/printers_handler.go`, Test `internal/web/printers_page_test.go`
- TDD: no (UI flow)
- UI flow: Flow 1
- Verify: `go test ./internal/web/ -run 'TestPrintersPageBadge|TestPrintersPageRunningJob|TestPrintersPageOffline|TestPrintersPageUnmatched|TestPrintersReadyToggle$' -count=1`
- Acceptance: Every rendered card, including a degraded `running` card, has `.printer-head` with `.status-badge` set to that card's word. `data-status` values are unchanged. `#ready-{id}` is still disabled only when `data-status` is `running`.
- Out of scope: overlay position, panel

### Task 1.3: Error overlay on the bottom
**Status:** done — `b94f79f`
- Files: Modify `internal/web/templates/printers.html`, Test `internal/web/printers_page_test.go`
- TDD: no (UI flow)
- UI flow: Flow 2
- Verify: `go test ./internal/web/ -run 'TestPrintersPageErrorOverlay$' -count=1`
- Acceptance: `.error-overlay` is positioned at the bottom of the thumbnail and clamps to two lines. Its `title` equals its text for an event message, for `errorMessage`, and for the fallback `Error`. A paused job whose latest event is not an error still has no `.error-overlay`.
- Out of scope: panel error text

## Batch 2: Printer panel
**Status:** done
**Scope:** Dialog, fragment, temperatures, open and close, 5 second stat notify. Excludes: pause, resume, stop, and the light post.

### Task 2.1: Parse heaters and chamber light
**Status:** done — `2299887`
- Files: Modify `internal/realtime/session.go`, Test `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -run 'TestParsePrinterStatTemperatures$' -count=1`
- Acceptance: `data.temperatures` with `nozzle_0`, `bed_0`, and `chamber_0` fills `PrinterStat.Heaters` in that order and `PrinterStat.ChamberLight` from `data.lights.light_chamber`. A present `temperatures` key, even empty, ignores `data.temps`. A missing `temperatures` key uses `nozzleTemp`, `nozzleTempTarget`, `bedTemp`, `bedTempTarget`, `chamberTemp`, and `chamberTempTarget`. `data.lights.chamber` is the fallback when `light_chamber` is absent. `light_work` does not set `ChamberLight`. A missing or non-`on`/`off` value leaves `ChamberLight` empty.
- Out of scope: display text, notify interval

### Task 2.2: Heater text
**Status:** done — `1a86047`
- Files: Modify `internal/web/printers_status.go`, Test `internal/web/printers_status_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/web/ -run 'TestFormatHeater$' -count=1`
- Acceptance: Current 210.4 and target 220.5 render `210° / 221°`. Current only renders `210°`. Target only renders `— / 220°`. The label for index 0 is `Nozzle`, `Bed`, or `Chamber`. Index 1 is `Nozzle 2`. A heater with neither pointer is omitted from the formatted list.
- Out of scope: HTML

### Task 2.3: Panel fragment
**Status:** done — `502395e`
- Files: Modify `internal/web/templates/printers.html`, `internal/web/printers_handler.go`, Test `internal/web/printers_page_test.go`
- TDD: no (UI flow)
- UI flow: Flow 3 steps 2–7
- Verify: `go test ./internal/web/ -run 'TestPrintersPagePanel$' -count=1`
- Acceptance: The page has `#printer-panel` outside `#printers-live`, hidden, with `#printer-panel-backdrop`, `#printer-panel-close`, `#printer-panel-error`, and `#printer-panel-body`. Each card contains `<template id="panel-{id}">` whose text includes the badge word, the job section for Printing, Paused, Sending, Error, and Ready, no job section for Unmatched and Offline, and `#panel-temps` only when a heater has a value. The fragment has no pause, resume, stop, or light control.
- Out of scope: click behaviour, posts

### Task 2.4: Open, close, and refresh the panel
**Status:** done — `2f3626e`
- Files: Modify `internal/web/templates/live.js`, Test `internal/web/live_script_test.go`
- TDD: no (UI flow)
- UI flow: Flow 3 steps 1 and 8–10
- Verify: `go test ./internal/web/ -run 'TestPrintersPanelScript|TestPrintersLiveScript$' -count=1`
- Acceptance: A click on the card copies the template into `#printer-panel-body` and shows `#printer-panel`. A click on the ready checkbox does not. Close, the backdrop, and Escape hide it. A snapshot refreshes the body from the new template and keeps `#printer-panel-error`. A snapshot that drops that printer hides the panel and clears the error. Queue snapshots and `TestPrintersLiveScript` still pass.
- Out of scope: form posts

### Task 2.5: Stat notify at most every 5 seconds
**Status:** done — `409458b`
- Files: Modify `internal/realtime/session.go`, Test `internal/realtime/session_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/realtime/ -run 'TestPrinterStatNotifyInterval$' -count=1`
- Acceptance: A message that changes percent, minutes left, or print job id schedules one callback on the 200ms path and does not also schedule a stat callback. `TestPrintProgressNotify` still counts one call within its one-second wait when the second payload changes `nozzleTemp` and leaves percent unchanged. With `SetStatNotifyInterval` set below that wait, that same temperature change counts a second call. The default interval is 5 seconds. The next stat-only change waits until that interval after the previous stat-only fire. A second payload with the same parsed heaters and `ChamberLight` does not schedule a call.
- Out of scope: HTML

## Batch 3: Job pause, resume, and cancel
**Status:** done
**Scope:** Job posts and the buttons that show when a current job exists. Excludes: printer commands and the chamber light.

### Task 3.1: Pause and resume client methods
**Status:** done — `1478a10`
- Files: Modify `internal/printago/client.go`, `internal/printago/store.go`, `internal/printago/client_test.go`, and every `CancelPrintJob` fake (`internal/web/live_view_test.go`, `internal/web/queue_page_test.go`, `internal/printago/store_test.go`, `internal/smartqueue/scheduler_test.go`, `internal/smartqueue/scheduler_pass_test.go`, `internal/jobs/filament_tagger_test.go`)
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -run 'TestClientPausePrintJob|TestClientResumePrintJob$' -count=1`
- Acceptance: `PausePrintJob` sends `PATCH /v1/print-jobs/pause` with `printJobIds` set to that one id. `ResumePrintJob` sends `PATCH /v1/print-jobs/resume` the same way. `ClientInterface` includes both. The store forwards them. Every existing fake still builds.
- Out of scope: status hold, HTTP routes

### Task 3.2: Job status hold
**Status:** done — `ebc54e7`
- Files: Modify `internal/printago/store.go`, Test `internal/printago/store_test.go`
- TDD: yes
- UI flow: Flow 4 step 3, Flow 5 step 3
- Verify: `go test ./internal/printago/ -run 'TestStorePausePrintJobHold$' -count=1`
- Acceptance: A successful pause of an id already in the active map sets that job's `Status` to `paused` before return. A successful pause of an id that is not in the active map does not create a row. A later active-job replace, including `RefreshActivePrintJobs` and an MQTT upsert, whose status is still `printing` leaves `GetActivePrintJobs` and `GetPrintJob` showing `paused`. A replace whose status is `paused` clears the hold. Resume holds `printing` the same way. A failed pause leaves the stored status and the hold unchanged. `CancelPrintJob` still deletes the job from the pending and active maps and clears a hold for that id. Writers of the held status are `PausePrintJob`, `ResumePrintJob`, `RefreshActivePrintJobs`, and the MQTT active-job upsert. Readers are `GetActivePrintJobs`, `GetPrintJob`, `CurrentJob`, and `Classify`.
- Out of scope: panel HTML

### Task 3.3: Job post routes
**Status:** done — `ed41641`
- Files: Modify `internal/web/server.go`, `internal/web/printers_handler.go`, Test `internal/web/printers_page_test.go`, `AGENTS.md`
- TDD: no (UI flow)
- UI flow: Flow 4, Flow 5, Flow 6 error paths for the HTTP result
- Verify: `go test ./internal/web/ -run 'TestPrintersPauseJob|TestPrintersResumeJob|TestPrintersCancelFromPanel$' -count=1`
- Acceptance: The three routes match `public-surface.md`, including `405`, `400`, inline `204`, inline `422`, and non-inline `303` to `/printers`. A successful pause leaves the next printers view with badge Paused. `AGENTS.md` lists the three routes and `queue.manage`.
- Out of scope: button markup, printer commands

### Task 3.4: Job buttons and panel errors
**Status:** done — `a5f09d4`
- Files: Modify `internal/web/templates/printers.html`, `internal/web/templates/live.js`, Test `internal/web/printers_page_test.go`, `internal/web/live_script_test.go`
- TDD: no (UI flow)
- UI flow: Flow 4, Flow 5, Flow 6
- Verify: `go test ./internal/web/ -run 'TestPrintersPageJobControls|TestPrintersPanelScript$' -count=1`
- Acceptance: A current-job fragment shows `#pause-print`, `#resume-print`, and `#stop-print` with the enabled state in Flows 4–6. Stop's confirm text is `Cancel this job?`. Dismissing it sends no request. A `422` from a panel form sets `#printer-panel-error` and does not add a banner inside `#printers-live`. A `204` clears `#printer-panel-error`. A Ready, Unmatched, or Offline fragment has none of these three job forms.
- Out of scope: `/printers/command`, chamber light

## Batch 4: Direct printer controls
**Status:** done
**Scope:** Printer pause, resume, and stop when there is no current job. Chamber light toggle and hold. Excludes: work light, job actions.

### Task 4.1: Printer command client methods
**Status:** done — `5736ba2`
- Files: Modify `internal/printago/client.go`, `internal/printago/store.go`, `internal/printago/client_test.go`, and the fakes listed in Task 3.1
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/printago/ -run 'TestClientSendPrinterCommand|TestClientSetChamberLight$' -count=1`
- Acceptance: `SendPrinterCommand` posts `/v1/printer-commands/send` with that printer id and `command` of `pause`, `resume`, or `stop`. `SetChamberLight(true)` posts `led-control`, `chamber_light`, and `on`. `SetChamberLight(false)` posts `off`. The store forwards both. Every fake still builds.
- Out of scope: light hold, routes

### Task 4.2: Printer command and light routes
**Status:** done — `b4a3087`
- Files: Modify `internal/web/server.go`, `internal/web/printers_handler.go`, Test `internal/web/printers_page_test.go`, `AGENTS.md`
- TDD: no (UI flow)
- UI flow: Flow 7 and Flow 8 HTTP results
- Verify: `go test ./internal/web/ -run 'TestPrintersCommand|TestPrintersChamberLight$' -count=1`
- Acceptance: Both routes match `public-surface.md`, including `invalid printer command`, `invalid light`, and `invalid light state`. `AGENTS.md` lists the routes and `printer.control`.
- Out of scope: toggle hold, button markup

### Task 4.3: Chamber light hold
**Status:** done — `a2c238c`
- Files: Modify `internal/web/printers_handler.go`, Test `internal/web/printers_page_test.go`
- TDD: yes
- UI flow: Flow 8 steps 3–4
- Verify: `go test ./internal/web/ -run 'TestPrintersChamberLightHold$' -count=1`
- Acceptance: A successful `POST /printers/light` with `state=on` renders `#light-chamber` checked while the stat still says `off`. A later stat of `on` keeps it checked and clears the hold, so a following stat of `off` renders it unchecked. A `422` does not set the hold. A second successful post replaces the hold.
- Out of scope: checkbox revert in the script

### Task 4.4: Printer buttons and the chamber toggle
**Status:** done — `6b8448d`
- Files: Modify `internal/web/templates/printers.html`, `internal/web/templates/live.js`, Test `internal/web/printers_page_test.go`, `internal/web/live_script_test.go`
- TDD: no (UI flow)
- UI flow: Flow 7, Flow 8
- Verify: `go test ./internal/web/ -run 'TestPrintersPagePrinterControls|TestPrintersPanelScript$' -count=1`
- Acceptance: A Ready, Unmatched, or Offline fragment shows the three buttons posting `/printers/command`, and Stop asks `Stop the printer?`. A current-job fragment does not post `/printers/command`. Every fragment shows `#light-chamber` labelled Chamber, checked only when the rendered light is on. A `422` from the light form restores the checkbox and sets `#printer-panel-error` to `Failed to set chamber light: ` plus the cause. No control is labelled Work.
- Out of scope: job-action forms
