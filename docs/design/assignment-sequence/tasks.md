# Tasks

## Testing

| Flow | Test |
|---|---|
| Flow 1 | `TestQueueAssignmentOrder` and `TestPrintersPageAssignmentOrder` |
| Flow 2 | `TestBuildPlanIgnoresBuildPlate` assigns the plate-only pair; `TestTagDiff` pins that printer id. Reservation timing stays covered by smart-queue-reconcile |
| Flow 3 | `TestBuildPlanOrder` (`prioritized before older`) and `TestQueueAssignmentOrder` |
| Flow 4 | `TestBuildPlanOrder` (`skips unassigned`) and `TestQueueAssignmentOrder` |
| Flow 5 | `TestBuildPlanPrefersMatchingPlate` and `TestPrintersPageAssignmentOrder` |
| Flow 6 | `TestBuildPlanPlateDoesNotTakeOnlyPrinter` |
| Flow 7 | `TestBuildPlanEachJobKeepsItsPlate` |
| Flow 8 | `TestBuildPlanEarlierJobGetsSharedPlate` |
| Flow 1 error | `TestQueuePlanErrorKeepsAssignment` already covers the queue; `TestPrintersPagePlanErrorKeepsNextJob` covers the printer page |

## Batch 1: The plan

**Scope:** `BuildPlan` ignores build-plate mismatches, prefers a matching plate when printers are equal, and stores `Row.Order`. Excludes: queue cell text, printer-card markup, removing the printer-page preview.

### Task 1.1: Plate tags do not block the plan

**Status:** done — `6dcab86`

- Files: Modify `internal/smartqueue/plan.go`, `internal/smartqueue/scheduler.go`, Test `internal/smartqueue/plan_test.go`
- TDD: yes
- UI flow: N/A
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestBuildPlanIgnoresBuildPlate|TestBuildPlanUserTagsPlate'`
- Acceptance:
  - `PlanInput.PrinterTags` maps a printer id to its tags. `publishRecomputed` fills it from the printers already loaded for that pass
  - `edgePrinters` calls `PreviewEdges` with those tags. `Edges` is unchanged
  - A failing comparison whose key is `build_plate_textured` does not by itself leave the job unassigned. The row is `StatusAssigned` to that printer
  - `user.tags` `&=build_plate_textured|nozzle_0.4` leaves the job unassigned when the printer tags omit `nozzle_0.4`
  - `user.tags` `&=build_plate_textured|nozzle_0.4` assigns the job when the printer tags contain `nozzle_0.4` and omit `build_plate_textured`
  - Writers of the pair: `BuildPlan` only. `Edges` is not a writer of the plan
  - Readers of `StatusAssigned` and `PrinterID`: `TagDiff` pins that printer when the plan is enabled; `assignedPrinterReady` can start the queue when that printer is ready; `assignmentLabel` shows that printer name; `noteAssignment` shows that label; `NextJobs` returns that job for an idle printer when `Enabled` is true
  - `Reserve` is not on the production path and stays unchanged
- Out of scope: `Row.Order`, the plate tie-break, queue markup, the printer page while `Enabled` is false
- Domain skills: N/A

### Task 1.2: Prefer a matching plate when printers are equal

**Status:** done — `5e23732`

- Files: Modify `internal/smartqueue/plan.go`, Test `internal/smartqueue/plan_test.go`
- TDD: yes
- UI flow: Flow 5, Flow 6, Flow 7, Flow 8
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestBuildPlanPrefersMatchingPlate|TestBuildPlanPlateDoesNotTakeOnlyPrinter|TestBuildPlanEachJobKeepsItsPlate|TestBuildPlanEarlierJobGetsSharedPlate'`
- Acceptance:
  - One job that can run on Alpha and Beta is assigned to Alpha when only Alpha's tags contain the job's `build_plate_*` token
  - The older job that can run on Alpha and Beta stays on Beta when the younger job can run only on Alpha, even if Alpha has the older job's plate token
  - Two jobs that can run on both printers are assigned so the older job gets the printer that has its plate token and the younger job gets the printer that has its plate token
  - When both jobs name the same plate token and only Alpha has it, the older job is assigned to Alpha and the younger job to Beta
  - A job the weight matching left unmatched stays unmatched
  - A job the weight matching assigned stays assigned
- Out of scope: `Row.Order`, HTML
- Domain skills: N/A

### Task 1.3: Store the setup number on the row

**Status:** done — `3859804`

- Files: Modify `internal/smartqueue/plan.go`, Test `internal/smartqueue/plan_test.go`
- TDD: yes
- UI flow: Flow 3, Flow 4
- Verify: `go test ./internal/smartqueue/ -count=1 -run 'TestBuildPlanOrder'`
- Acceptance:
  - `Row.Order` is `0` for waiting, incompatible, merged, and unreadable rows
  - Assigned rows are numbered from 1. A prioritized normal job is a lower number than an older normal job. An older normal job is a lower number than a younger normal job. Equal `createdAt` gives the smaller job id the lower number
  - A priority-1000 job is numbered after every assigned normal job. A prioritized priority-1000 job is numbered before a priority-1000 job that is not prioritized
  - `SkipLowPriority` leaves a priority-1000 job at `StatusWaiting` and `Order` 0
  - `Snapshot` returns the stored `Order`
- Out of scope: rendering the number
- Domain skills: N/A

## Batch 2: Both pages

**Scope:** Show `Row.Order` on `/queue` and `/printers`. The printer page reads the published plan while smart queue is off.

### Task 2.1: Queue cell shows the setup number

**Status:** done — `85da183`

- Files: Modify `internal/web/handlers.go`, `internal/web/live_view.go`, `internal/web/templates/queue.html`, Test `internal/web/queue_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 3, Flow 4
- Verify: `go test ./internal/web/ -count=1 -run 'TestQueueAssignmentOrder|TestQueuePlanErrorKeepsAssignment'`
- Acceptance:
  - An assigned row with `Order` 1 and printer name `Alpha` renders `1 · Alpha`. `#assignment-order-{jobID}` text is `1`
  - An empty printer name renders `1 · {printerID}`
  - A grouped row lists `N · Name` lines sorted by ascending `N`
  - Waiting, incompatible, merged, and unreadable cells keep their current sentences and have no `#assignment-order-…`
  - A failed pass that keeps the previous rows still shows those numbers, and the banner is `plan.Err`
  - The best-matching printers column is unchanged
- Out of scope: the printer page
- Domain skills: N/A

### Task 2.2: Printer card shows the same number

**Status:** done — `89d6456`

- Files: Modify `internal/web/printers_next.go`, `internal/web/printers_handler.go`, `internal/web/templates/printers.html`, Test `internal/web/printers_next_test.go`, `internal/web/printers_page_test.go`
- TDD: no (UI flow test)
- UI flow: Flow 1, Flow 5, Flow 1 error
- Verify: `go test ./internal/web/ -count=1 -run 'TestNextJobs|TestPrintersPageAssignmentOrder|TestPrintersPagePlanErrorKeepsNextJob|TestPrintersPageSharedNextJobIgnoresBuildPlate'`
- Acceptance:
  - `NextJobs` uses assigned rows from a non-nil plan when `Enabled` is false. The idle online printer named on the row shows that job
  - Two idle printers no longer both show the earliest job. Each shows the job `BuildPlan` assigned, or no next job
  - The card that shows the next job includes `#assignment-order-{printerID}` at the top right of that thumbnail, and its text equals `Row.Order`
  - A running, offline, or unassigned printer has no `#assignment-order-…`
  - The handler does not call group matching or troubleshoot to choose the next job
  - A nil plan leaves every printer without a next job
  - `plan.Err` is the banner. When the published rows are still present, the next jobs and numbers stay
- Out of scope: changing `BuildPlan`, the best-matching printers column
- Domain skills: N/A
