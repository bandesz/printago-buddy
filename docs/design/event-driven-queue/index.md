# Event-driven Smart Queue and shared printer data

**Status — complete.** [Implementation tasks and verification](tasks.md)

The goal is to keep both pages and automated writes consistent with Printago while avoiding repeated requests for unchanged data. Keep the in-memory store and atomic local state file. The seven decisions below replace conflicting behavior in earlier designs as their tasks land. Preserve the switch lifecycle in [smart-queue-reconcile](../smart-queue-reconcile/) and the shared numbering in [assignment-sequence](../assignment-sequence/).

## Operator decisions

1. **Oldest first.** Within a lane, consider visible pending jobs by ascending creation instant, then stable job ID. Remove exponential weights and all half-life configuration. Preserve merged-child and unreadable-job exclusions.
2. **Use all feasible printers.** Process prioritized normal, normal, prioritized low, then low. Skip both low lanes when disabled by Printago. A later job may move an earlier job to another suitable printer but may never displace it. Use this same order for consecutive setup numbers.
3. **Only build plates are flexible.** Preserve the original plate requirement for Printago to enforce. Maximize plate matches after fixing the selected jobs, then favor earlier jobs on ties and use stable printer IDs. Show the required plate, without change instructions. Never relax nozzle, material, model or unrelated tag requirements. Keep existing readiness and dispatch gates separate from compatibility.
4. **Preview while off.** Run the same planner in both modes. Off mode issues no automatic reservations or dispatch, apart from completing disable cleanup. Preserve manual priority actions. On mode publishes assignments after successful reservations. Switching off restores matching and the saved merging value. Shutdown leaves the desired switch alone.
5. **Stream first.** Apply ordered MQTT events immediately. Debounce scheduling changes by 500 ms. Use REST for snapshots, missing data, matching and the reconciliation schedule below. Remove unconditional 15-second scheduling.
6. **Pause immediately on disconnect.** Keep cached views, manual controls, desired switch state and reservations. Stop all automated writes including filament tagging, retries and cleanup. Continue recovery reads. Resume only after subscriptions, critical data and queued changes are synchronized.
7. **One presentation of each assignment.** Render both pages from one consistent snapshot and plan. Keep the separate filament ranking only in preview mode.

## Reconciliation schedule

| Data | Interval or trigger |
|---|---|
| Pending jobs | 5 minutes |
| Active jobs | 15 minutes, including missing referenced job recovery |
| Printers and slots | 30 minutes each |
| Materials and variants | 6 hours each |
| Part assignments | MQTT plus missing distinct part IDs on demand |
| Store settings | 60 seconds, refresh on relevant settings writes |
| Group matching | Relevant changes and every 5 minutes for a nonempty eligible queue |
| Troubleshooting | On demand for invalidated groups with tag failures |
| Printer telemetry | MQTT only |

Do a full required snapshot on connection. Coalesce simultaneous triggers, skip identical results and avoid duplicate reads during reconnect. Refresh troubleshooting evidence when its inputs change or the scheduled matching reconciliation requires revalidation. Include retry, pagination and recovery calls separately in request metrics.

## Observable flows

| Flow | Expected result |
|---|---|
| F1. A pending job starts, pauses, resumes and finishes | It leaves the queue on start, appears on its printer and clears on completion without waiting for REST. A requeued job returns once. |
| F2. An older flexible job and a newer restricted job compete | A can use P1 or P2, B only P1. Assign A to P2 and B to P1 even if A prefers P1's plate. With only P1, A wins within its lane. |
| F3. The switch changes | On shows **Assignment** and **Next**. Off shows **Preview** on both pages and **Filament Matches** on the queue. Preserve numbering and the required plate in either mode. |
| F4. The broker drops during a pass | Both pages immediately show “Connection lost · Automation paused”. Show “Synchronizing data” on reconnect or “Incomplete data · Automation paused” if critical loading fails. Clear the warning after recovery. No stale pass resumes. |
| F5. An operator opens both pages | Each copy shares its job ID, name, thumbnail, filament colors, required plate, priority and setup number. A grouped row with five copies and two assigned shows two numbered lines and three waiting if all remaining copies are waiting. Preserve other statuses and identify the individual target of each action. |
| F6. A printer reports progress | Update its card and the shared availability estimate. Only confirmed idle means zero. Use fresh remaining time for printing printers. Skip offline, paused, unknown or missing samples. Hide the estimate when none is reliable. |
| F7. A job references an unseen part | Load existing assignments once per part. Distinguish unknown, failed and successfully empty. Update both pages on arrival. |
| F8. The queue is quiet | No matching on page loads, telemetry or idle 15-second boundaries. Scheduled reads follow the table. A burst of related job changes produces one scheduling pass after settling. |

## Implementation choices to validate

- Use a connection generation and a scheduling revision. Health changes bypass debounce. Reject stale results before publication and before each write. Cancel in-flight calls where possible and reconcile uncertain outcomes before retrying. Already accepted remote writes cannot be recalled.
- Treat jobs, printer occupancy, printers and slots as critical to scheduling. Require matching evidence and known settings for affected decisions. Preserve the last successful low-priority setting on a transient failure and exclude low jobs until first known. Filament tagging also needs materials and variants. Isolate optional display failures from unrelated operations.
- Verify Printago's actual visibility fields, partial event shapes, tag comparison representation and assignment pagination against fixtures and the bundled spec before relying on them. Use targeted recovery for ambiguous events. Never infer compatibility from missing troubleshooting details.
- Retire the old poll interval setting with a migration notice. Use the agreed intervals as defaults. A legacy state file must load without losing switch, priority IDs or merging snapshot. Ignore obsolete half-life data and omit it on the next normal save.

## Public surface and assumptions

GET /queue and GET /printers retain their live subscriptions and manual controls. GET /queue opens a preview when disabled. POST /half-life with halfLife=1h no longer changes state or redirects to a success message. Remove the endpoint and ignore QUEUE_POLL_INTERVAL even when malformed. No new public API, permission or state file is required. Assume a single daemon per store and UTC instant comparisons. Multi-writer coordination, changing physical plates and deployment are outside this implementation.

## Production checks

- Shutdown (1.3). On SIGINT or SIGTERM stop scheduling, cancel workers and bound drain to 60 seconds. Keep outbound deadlines (REST at most 30 seconds per attempt) and cancel obsolete generations.
- Consistency (2.1–2.5, 4.3). Reflect confirmed actions locally or invalidate and refresh before reuse. Serialize switch changes, retain newer events over delayed reads and distinguish missing evidence from confirmed absence. Keep the last view with F4 warnings.
- Caching (2–5). Protect Printago request capacity. Scope data to the configured store and latest collection, assignments to known parts, matching to current groups and generation. Replace on reconciliation at the intervals above, discard obsolete evidence on dependency changes and keep only last good display data through outages.
- Concurrency (1–5). Queue ordered events and coalesce work in Go workers. Limit data locks to memory operations without nested locks or network calls. Upsert by entity ID, diff desired tags and reconcile uncertain dispatches by job and printer before retry.
- Dependency boundaries (1–6). Inject the REST client, clock or timers and broker delivery at their edges. Use local servers, controlled time and fixture events for verification.

## Implementation status

Baseline SHA `eafc9936199d8149c8fb15df9d255ae48ab0df86`. No deferrals. All 23 tasks in six batches passed independent review. See [task ledger](tasks.md) for gates and commits.

### Review fixes

- Cycle 1 at ae9395e7fce6132511191e1390e2e68958135a3d requested changes. Commit 84f098d0380b830fac5799f9c30e1761f8c122b9 requires complete job scheduling inputs, protects operator edits during filament tagging, records successful dispatch before cancellation and separates scheduler state operations from callbacks and data locks. Commit 42dc8f435cde734056014c351d4ba7716e1d4419 corrects a duplicate priority field in the replay fixture.
- Cycle 2 at 42dc8f435cde734056014c351d4ba7716e1d4419 requested changes. Commit 9a443b53c629bb78941e047eb9f0a528e049e5c6 recovers planning inputs for active jobs before requeue and displays a saved enabled switch even when startup cannot synchronize.
- Cycle 3 at 9a443b53c629bb78941e047eb9f0a528e049e5c6 requested changes. Commit 11e26e2bc9ecaee20bf3c7dac0b8e0d38a91f5dc protects newer readiness observations from delayed confirmations. Commit 09c9eacd11760e61e77062642974588139d7855a shares successful switch writes between manual and background requests.
- Cycle 4 at 09c9eacd11760e61e77062642974588139d7855a requested changes. Commit a3399637df18e5ad3f879b476614585910e8db5e retains dispatch history through revalidation and rejects incomplete or duplicate matching evidence.
- Cycle 5 at a3399637df18e5ad3f879b476614585910e8db5e requested changes. Commit ee930cdb845cfa8061df33dd8d00b19e52dea496 preserves fields omitted by sparse events and pauses automation through point recovery and ordered event drain.
- Cycle 6 at ee930cdb845cfa8061df33dd8d00b19e52dea496 requested changes. Commit 9d945eb44cbd4b33eef5b110f7622e62aac8fb9f protects buffered sparse inserts and classifies retries for matching and troubleshooting.
- Cycle 7 at 9d945eb44cbd4b33eef5b110f7622e62aac8fb9f requested changes. Commit fc104e5036acd8fd52f393179df9594963356c60 rejects unknown printers and requests a bounded fleet refresh before rematching.

### Verification

Independent security and implementation reviews approved `fc104e5036acd8fd52f393179df9594963356c60`. All eight packages passed uncached tests and race tests. Vet, lint, build and all batch commands passed. Lint reported zero issues.

| Flow | Local evidence |
|---|---|
| F1 | TestStoreJobTransitions, TestActiveRequeueRetainsPlanningInputs and TestReplayBurst |
| F2 | TestBuildPlanAlternatingPathAcrossLanes and TestBuildPlanExhaustivePlacement with 500 graphs and shuffled inputs |
| F3 | TestSmartQueueInline, TestRestartSwitchBeforeSynchronization and TestReplayInterruptedRestart |
| F4 | TestSharedAutomationHealth, TestReplayRejectedSubscription and TestRecoveryFencesPollThroughDrain |
| F5 | TestGroupedSetupPresentation, TestSharedPresentationRevision and local Chrome fixtures at 390 and 1440 pixels |
| F6 | TestTelemetryUpdatesOnlyAffectedArticle, TestFallbackStatExpiry and TestReplayBurst |
| F7 | TestAssignmentArrivalForNewJobs and TestAssignmentArrivalRetriesNewRESTPart |
| F8 | TestHourlyRequestBudget, TestLiveViewerTraffic and TestQuietQueueAndBurst |

Implementation defaults include a two-second maximum burst delay, ten-second collection deadlines, exponential retries from one second to one minute and one-minute telemetry expiry when no valid expiry is supplied. The store limits unresolved assignment patches to 1,024 IDs. At capacity it can evict any pending ID. Assignment reads use paginated per-part requests.

External checks remain unverified. See the [operator checklist](../../../README.md#upgrade-and-rollback-checklist) for test-store validation, permission checks, backups and remote settings and reservations. No live changes or deployment were made.
