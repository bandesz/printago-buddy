# Implementation tasks

**Status — in progress.** Follow the [decisions, intervals and flows](index.md). Work in batch order. Each checkbox is a reviewable change including its tests. Write failing regression tests first for changed behavior. Use fake clocks, an instrumented fake Printago server, controlled MQTT delivery and temporary state files. No live printer actions are needed.

## Batch 1 — Establish the baseline and stop unsafe writes

Batch done. Backend tests passed. Security approved 757edb0759f3d4234d7b78670ac90c53838bb44c. Baseline 2b65df6683a6c66f6c783fd99cd91e516d3e2d47. Security review 1 at 742a3d3a2fb7a28c4d6378c187aaa69a89f28836 requested safe errors in 1.1.

- [x] **1.1 Count requests.** In `internal/printago/client.go` record method, endpoint template, outcome and duration. Count actual pages and retries. Add test counters for cache hits, planner passes, view builds and writes. Capture current idle, burst and reconnect traffic. Avoid IDs, tokens and payloads in metric labels.
  - Done. Baseline 2b65df6683a6c66f6c783fd99cd91e516d3e2d47. 257558cfdb078d18c3537db0f45121220ca1e695 review 1 requested retry classification fix. 2e04a9cca21848dcd97920f8ad75a71992f6e942 review 2 requested settings and split retry fix. e71b58029a0e02c0808d19d794db88c1be7b8874 review 3 requested changes. User authorized continuing past three reviews. Approved f8e9cf24581e6bbaf33614e1c0b08a12cb5aec9d. Security fix and approval 757edb0759f3d4234d7b78670ac90c53838bb44c
  - Resolved finding (Important). In internal/smartqueue/scheduler.go the cleanup paths at 584 and 688 omit retries. The enabled path at 615 marks the entire pass including previously unattempted pins. Track failed operations individually across polls, clear on success or supersession and keep identifiers out of logs. Add HTTP log tests for a repeated failed cleanup and a first pin failing before the second is attempted. Repeat batch verification and independent review before 1.2.
  - Local baseline (GETs, matching calls, writes) for explicit preview polls and one view per phase was (11,1,0) cold, (5,4,0) idle minute, (2,1,0) after 100 inserts and (11,1,0) reconnect. Batch 1 Verify and TestQueueTrafficBaseline passed at the reviewed head. Feature checks follow batch 6.
- [x] **1.2 Order and validate the stream.** In `internal/realtime/session.go` preserve delivery order using lightweight callbacks. Check subscription acknowledgments including rejected topics. Retry failures. Fence callbacks and queued batches by connection generation. Test a disconnect during subscribe and during snapshot load.
  - Done. Baseline f8e9cf24581e6bbaf33614e1c0b08a12cb5aec9d. Approved 8257890f1bc73d7fcc12810a17d7b67c208680ff
- [x] **1.3 Gate automation.** Wire store health through `cmd/printago-buddy/main.go`, `internal/smartqueue/scheduler.go` and `internal/jobs/filament_tagger.go`. Start paused. Cancel obsolete work and check health before each automated settings, reservation, dispatch or tag write. Preserve manual actions and defer automatic follow-up until recovery. F4 must pass even between tag batches and immediately before dispatch.
  - Done. Baseline 8257890f1bc73d7fcc12810a17d7b67c208680ff. e46ea7098a27b65621d737d0dd2b5f8f69ff7c29 Review 1 requested joining the store worker on shutdown. Approved 742a3d3a2fb7a28c4d6378c187aaa69a89f28836

Verify with `go test -count=1 ./cmd/... ./internal/{printago,realtime,smartqueue,jobs}`.

## Batch 2 — Make the store authoritative

Batch done. F1 TestStoreJobTransitions and TestPrintersPageRunningJob, F4 TestAutomationBetweenWrites, F7 TestAssignmentArrivalRefreshesBothViews and F8 TestReconciliationSixHours passed under race. No new sensitive scope. Baseline 757edb0759f3d4234d7b78670ac90c53838bb44c

- [x] **2.1 Correct membership.** In `internal/printago/{types,store}.go` implement one job transition path for snapshots, full entities, partial updates, deletes and successful local actions. Index visible pending and relevant active jobs separately. Preserve omitted build/thumbnail fields and respect explicit nulls. Recover unknown partial rows without inserting incomplete jobs. Replace tests that currently accept dual membership. Cover F1, hidden jobs, failed jobs, cancellation and stale REST responses.
  - Done. Baseline 757edb0759f3d4234d7b78670ac90c53838bb44c. b97831ae602f09ab6230f925c9159f4a33d4bc84 Review 1 requested preserving partials over lagging GETs and independent row processing. b5948cc037711cbfa75fa9f7bc17f04b416f3a51 Review 2 requested ambiguous status-only recovery and early action echo handling. f0c0c66dec808c58138dbcb1748be682129a81c0 Review 3 requested INSERT completeness parity. 768007f81f193fce7a9f1a81d06e6ca9c30619bf Review 4 requested fencing delayed pause and resume responses against intervening events. 5e32aad7b874b6318ba8869d13734f78c7938bed Review 5 requested cancellation fencing on requeue and reconnect. 4d769ad937154e4ea61dd3e70b60643b4312c460 Review 6 requested distinguishing lifecycle transitions from ordinary field updates. Approved c47d773ce3acb4bbf903a69e17411470204c5909
- [x] **2.2 Publish coherent snapshots.** Add an immutable read snapshot, collection revisions and typed changes. Protect newer MQTT updates and deletions during REST reads, including overlapping active and pending reads. Drain buffered events before declaring readiness. Report malformed updates and schedule scoped repair. Test duplicate events, disconnect/reconnect races and unchanged refreshes.
  - Done. Baseline c47d773ce3acb4bbf903a69e17411470204c5909. 5d3cde670d7dd167e9c30d64724de4bcec994f10 Review 1 requested sparse printer and slot repair, identity validation and optional isolation. eb69389900c358df7bf18d0c6746327fc856dafe Review 2 requested job identity validation and replay over lagging repair reads. bc26aeef76f8875bfda80f4b2a8b304bb18d914d Review 3 requested patch replay for optional collections and fresh repair fences. 6a59548e248def29a763230b67a27b079692fc68 Review 4 requested field-level repair replay and job fences from trigger. 5976619e2b805205ba6ccf8efa9e108a14b011e8 Review 5 requested expiring unresolved patches after authoritative omission. 3824091553f688e68ccbc8e9866816107fcec931 Review 6 requested null patch rejection. b00b868bbd4c069ec94d873c44e32b1007968e0e Review 7 requested supplied job status validation. 89daa38a9aa3f798bd3f91b3d0d56c739aeb5c14 job validation then 71e5e94c79aa9b27d6734956994e6b6b63387881 printer validation. Review 8 requested membership reconciliation on omission during repair. Approved 9b88790ae3320e79cdb0c6723eb45827a897acd7
- [x] **2.3 Index assignments.** Replace per-job scans and goroutines with lookups by part ID. Deduplicate concurrent misses, handle assignment moves/deletes, retain successful results on partial failure and retry failed parts. Evaluate paginated bulk loading against distinct-part cost before adopting it. Cover F7.
  - Done. Baseline 9b88790ae3320e79cdb0c6723eb45827a897acd7. 895b66b803e618e2bb465fa11a9ac93c1afa8e28 Review 1 requested two-way demand sharing and bounded part retention. 76e0113691e2e768c9faaa6a06c8e570b77af509 Review 2 requested bounding unrelated assignments and merging pending patches on demand. Approved 1cf9b938ac453c33470962ebabb0b4e8038956f0
- [x] **2.4 Share settings.** Replace per-view and repeated scheduler GETs with one synchronized settings snapshot. Use the same value for planning, signatures and both pages. Preserve the fresh merging snapshot required at enable. Invalidate on writes, coalesce concurrent requests and test failed reads before and after first success.
  - Done. Baseline 1cf9b938ac453c33470962ebabb0b4e8038956f0. Approved 3d77acb2ce09714bbad3c5cd6544782279d8b3fd
- [x] **2.5 Schedule reconciliation.** Implement the interval table with per-collection timeout, bounded backoff and cancellation. Retry failed startup collections without a broker reconnect. Maintain last good values and explicit health. Verify with a simulated six-hour clock. Keep the current pending safety interval during development until F1 and recovery tests pass.
  - Done. Baseline 3d77acb2ce09714bbad3c5cd6544782279d8b3fd. 0d4f94e2bcc033b6bf940e80de6774c6b04be97e Review 1 requested cancelling affected passes on health failure and audit requires outage recovery reads. b56ecc1e3aa3d0a314b86dcafb6f082d8a8ae7d8 Review 2 requested preserving schedules through interrupted reconnect. Approved cb938c0b45553703e65cb62cb8800e925aef2f7a

Verify with `go test -race -count=1 ./internal/{printago,realtime,web,smartqueue}`.

## Batch 3 — Replace weighting with deterministic selection

Batch done. F2 TestBuildPlanExhaustivePlacement and F3 TestQueueRetiresHalfLife passed. Security approved 6b00e6f1cd53afd530e869bf96d148781f47df4c. Baseline cb938c0b45553703e65cb62cb8800e925aef2f7a

- [x] **3.1 Define compatibility.** In `internal/smartqueue/{edges,plan,scheduler}.go` normalize required plate tags from direct keys and compound user tags. Ignore only plate requirements and Buddy's own reservations when selecting candidates. Preserve all original operator requirements on writes. Treat missing checks, missing group members or incomplete retries as unknown. Test mixed nozzle/plate tags and missing evidence.
  - Done. Baseline cb938c0b45553703e65cb62cb8800e925aef2f7a. 99f0b5d27aa9df95b1985960668debe37a825155 Review 1 requested direct hard tag evidence before relaxing plate failures. Approved c99e3f88b836ce7aca76d3927cde987b260f9c1d
- [x] **3.2 Select jobs.** Replace age weights in `matching.go` and `plan.go` with ordered augmenting paths. Process jobs in lane, creation time and ID order. Accept a job if an alternating path reaches a free printer while retaining all previous selections. Allow paths across lanes. Skip jobs without edges and stop once capacity is full. Reuse this order for numbering.
  - Done. Baseline c99e3f88b836ce7aca76d3927cde987b260f9c1d. Approved c5eb6c78e3a9656bbb25764f12c1ae5f767966e1
- [x] **3.3 Optimize printer placement.** Re-pair only selected jobs on allowed edges. Optimize the total number of plate matches, then earlier jobs, then stable IDs. Keep the optimization matrix bounded by printer capacity. Test F2 and compare small generated graphs to exhaustive enumeration, including shuffled input, equal ages, very old jobs and disabled low priority. Benchmark 100, 500, 1,000 and 5,000 jobs with 20 printers.
  - Done. Baseline c5eb6c78e3a9656bbb25764f12c1ae5f767966e1. Approved 28321922bae72185027ebf121ad15c77cdfac375
- [x] **3.4 Remove half-life end to end.** Delete weight code and obsolete tests. Remove state fields, parsing, scheduler APIs, signature inputs, web routes, form, JavaScript and associated tests. Round-trip a legacy state fixture through a real switch or priority update. Confirm all unrelated fields survive.
  - Done. Baseline 28321922bae72185027ebf121ad15c77cdfac375. Approved 6b00e6f1cd53afd530e869bf96d148781f47df4c

Verify with `go test -count=1 ./internal/{smartqueue,web}` and `go test -run '^$' -bench . -benchmem ./internal/smartqueue`.

## Batch 4 — Replace polling with event-driven planning

Batch done. F3 F4 TestStoreExecution and F8 TestPreviewIdleAfterCleanup passed under race. No sensitive scope. Baseline 6b00e6f1cd53afd530e869bf96d148781f47df4c

- [x] **4.1 Schedule changes.** Connect store changes to `Scheduler.Run`. Debounce relevant bursts by 500 ms with bounded delay under continuous traffic. Coalesce concurrent work, retain changes arriving during a pass and keep retry timers independent. Preserve immediate switch handling. Reuse the plan for readiness-only dispatch when compatibility remains valid.
  - Done. Baseline 6b00e6f1cd53afd530e869bf96d148781f47df4c. 67ae55afcd1a5ddb8ba3f54ee9fe3ed14797c1e7 Review 1 requested independent read retry and tag hold deadlines. 01e2caf4381423486b7a2e2479490a0df23a9e5e Review 2 requested direct priority recompute retry notification. 5abcb88253c126316cdace0097f415c8ff4119ea Review 3 requested simultaneous matching failure and cleanup hold retry. 88a4475d0b5575a09d3e70903a9589775307e6df Review 4 requested independent settings retry during cleanup. f75ef4bf056637b079ee862b473555be758a5011 Review 5 requested follow-up pass for canceled priority waiter. 6ff325df233b4d3dbbe211d2a336942eed63c2ec Review 6 requested replacement preview on failed manual priority rollback. Approved 31572213b322dbb75410ae3c9ad3e0576114b89a
- [x] **4.2 Avoid remote work before matching.** Compute a local input revision before API calls. Track job membership, parent, requirements, priorities, printer and slot state, material dependencies and settings. Separate local-only preferences from remote compatibility changes. Skip empty matching calls, cache group results and troubleshoot only affected groups. Invalidate on reconnect, relevant changes and scheduled revalidation.
  - Done. Baseline 31572213b322dbb75410ae3c9ad3e0576114b89a. 49c5a034044ddf47d9c42c9d30d9d6c4cc6e003c Review 1 requested evidence reuse on irrelevant concurrent changes. Approved 978b5726563b30597af9b9894a08a32417546bcb
- [x] **4.3 Validate before execution.** In `signature.go` preserve job/group-to-printer associations and readiness per pair. Test swapped verdicts with identical aggregate checks. Reject obsolete responses. Keep reservation diffing, backoff, truncated-response handling and dispatch retries. Ignore reservation echoes for replanning but detect drift. Never dispatch after incomplete writes. Re-evaluate on plate and ready changes. Verify F3, F4 and F8.
  - Done. Baseline 978b5726563b30597af9b9894a08a32417546bcb. 4bb99157082e341a7ae4485703a71dccd67d53dc Review 1 requested preserving confirmed tags through unrelated updates. efcb58e7193cef0fb1a7a380879682199bd3f50b Review 2 requested retaining uncertainty after partial health recovery. fc998a1fc5573806f6ebeb95ba264d17dc200586 Review 3 requested protecting write recovery from concurrent metadata. Approved 0de42b747b701e97df22b2ffec33dc6797efc2c6
- [x] **4.4 Remove the legacy ticker.** Update `internal/config`, main wiring, tests and `mise.toml`. Verify preview mode performs no automatic writes after cleanup and never wakes on the former poll interval.
  - Done. Baseline 0de42b747b701e97df22b2ffec33dc6797efc2c6. 29cab687121dce69560fde5ee082af7ac2decd5d Review 1 detected race on fixture calls. Approved 28a79e6b200f86e91322b22e11e3daaac8e903a3

Verify with `go test -race -count=1 ./cmd/... ./internal/{config,printago,smartqueue,jobs}`.

## Batch 5 — Make both pages agree

Batch done. Chrome fixtures at 390 and 1440 px plus HTTP, sockets and goja passed. F1 TestPrintersPageRunningJob, F3 F5 TestGroupedSetupPresentation, F4 TestSharedAutomationHealth, F6 TestTelemetryUpdatesOnlyAffectedArticle, F7 TestAssignmentArrivalForNewJobs. Security approved bc7608c309664dd3c66a5511277b0c31b7155c73. Baseline 28a79e6b200f86e91322b22e11e3daaac8e903a3

- [x] **5.1 Share presentation data.** In `internal/web/{live_hub,live_view,printers_handler,printers_next,handlers}.go` render a consistent store snapshot and matching plan revision. Resolve current printer names by ID. Suppress obsolete pairs during replanning. Use the same job presentation and setup number on both pages. Remove the web settings cache and per-job assignment fan-out.
  - Done. Baseline 28a79e6b200f86e91322b22e11e3daaac8e903a3. 2fe54122eb1368959dde85a1a2bd3ab645736831 Review approved but F7 audit requires automatic demand on previously unseen parts. Approved 4b3e797316065712ccba00da076b956f70a9da1d
- [x] **5.2 Update templates.** Implement F3 and F5 in `templates/{base,queue,printers}.html` and `live.js`. Keep plate and priority distinctions when grouping copies. Display remaining counts by status. Preserve per-job action targets. Skip filament ranking while enabled. Test switch transitions, renamed printers and grouped jobs.
  - Done. Baseline 4b3e797316065712ccba00da076b956f70a9da1d. Approved d49af925aedc7193a507f0e0fe50270e34ae2feb
- [x] **5.3 Share health and availability.** Implement F4 and F6 in `printers_status.go` and the hub. Invalidate stale telemetry on reconnect. Distinguish missing activity from confirmed idle. Test missing countdowns, paused/offline printers and recovery.
  - Done. Baseline d49af925aedc7193a507f0e0fe50270e34ae2feb. c80d89727cd0b2d24a154000c55f6013b6fe74ca Review 1 requested bounded telemetry expiry and consistent opening status. 0258e5169318f94695502a747278a513a55fd6ab Review 2 requested lock-free health and bounded stat sequencing. Approved ae9b1f641a91e602dcae060088e5c818ff38870d
- [x] **5.4 Limit rendering work.** Route typed changes to affected views. Progress updates affect the relevant card and shared badge. Heater, light and plug changes affect only the card. Preserve reconnect snapshots, ordering and slow-client isolation. Assert zero queue rebuilds and zero Printago requests for telemetry alone.
  - Done. Baseline ae9b1f641a91e602dcae060088e5c818ff38870d. Approved bc7608c309664dd3c66a5511277b0c31b7155c73

Verify with `go test -race -count=1 ./internal/web`. Exercise initial HTTP, WebSocket diffs and browser-side updates with the existing httptest, WebSocket and goja harnesses. Check both desktop and narrow layouts with fixtures.

## Batch 6 — Integration and rollout

Batch done. Replay and budget tests passed. No new sensitive scope. Baseline bc7608c309664dd3c66a5511277b0c31b7155c73

- [x] **6.1 Prove the request budget.** After warm-up simulate (0, 60 minutes] with one page per status, stable healthy data, no missing IDs, no tag failures, no manual actions and no retries. Expect 60 settings GETs, 12 pending GETs, 12 active-status GETs, two printer GETs and two slot GETs. That is 88 GETs excluding any independently due six-hour refresh. Expect 12 matching POSTs for a stable eligible queue or zero for an empty queue. Repeat in both modes. Page opens and extra viewers must add zero Printago calls. Test pagination, troubleshooting, failures and reconnect separately.
  - Done. Baseline bc7608c309664dd3c66a5511277b0c31b7155c73. Approved d4200dc9b9c319edc9ddaaaab85eff56f4ab59e2
- [x] **6.2 Replay real sequences with fixtures.** Exercise F1–F8 through the wired system. Include a 100-job burst, broker loss mid-write, failed subscription, partial snapshot, recovery, disable cleanup and restart with legacy state. Confirm no duplicate dispatch or stale publication. Compare request counts and matching benchmarks with the baseline.
  - Done. Baseline d4200dc9b9c319edc9ddaaaab85eff56f4ab59e2. Approved 95551a6d3b1931aea4f3640d2bf137666a15da29
- [x] **6.3 Document and release.** Update README, AGENTS.md, configuration examples and design catalogue. Document intervals, permissions, retired settings, outage behavior and migration. Mark prior design sections superseded. Verify the build, tests, race detector, vet and lint. Validate in preview with a test store before enabling automatic writes. Keep a state backup and verify actual Printago settings and reservations before any rollback.
  - Done. Baseline 95551a6d3b1931aea4f3640d2bf137666a15da29. Approved 4c30a3e17585932a62c211c4a984bba04e5b7d65

Final checks

```sh
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
golangci-lint run ./...
go build -o bin/printago-buddy ./cmd/printago-buddy
```

## Task contracts and verification

Each numbered item defines acceptance. Apply its batch Verify commands to each task, including final checks for batch 6. Use TDD for all code changes and adjacent Go test files. Documentation in 6.3 uses direct verification. Each batch excludes later batch changes. Test flow references at the affected layer until the HTTP, WebSocket and goja checks in batch 5 and wired fixture replay in batch 6. No framework-specific UI skill applies.

| Tasks | Additional files and flow coverage |
|---|---|
| 1.1 | client and local test harnesses for store, scheduler and web counters, F8 |
| 1.2–1.3 | realtime session, store health, scheduler, reservation helpers, main and tagger, F4 backend including bounded shutdown |
| 2.1–2.5 | printago store, types, client, realtime session, settings and assignment consumers in scheduler and web handlers, F1/F4/F7/F8 |
| 3.1–3.3 | smartqueue edges, tags, reserve, matching, plan and scheduler, F2/F3 |
| 3.4 | smartqueue weight, state, plan, scheduler and signature, web server, handlers, live view, queue template and live.js, F3. Remove every half-life writer and reader including live payloads |
| 4.1–4.4 | smartqueue scheduler, signature, reserve, store notifications, config, main and mise.toml, F3/F4/F8 |
| 5.1–5.4 | web files named above plus live_diff.go, server.go, main and realtime stats, F1/F3–F7. Scheduler publishes numbered pairs, queue and printer HTTP and live builders consume the same revision or omit stale pairs |
| 6.1–6.2 | cmd/printago-buddy and internal integration tests and testdata, F1–F8 |
| 6.3 | README, AGENTS.md, mise.toml and docs/design, F1–F8. Live preview, backups, remote checks and deployment remain operator steps |

## Fixture comparison

Isolated copies of eafc993 and d4200dc ran the same BuildPlan workload with Go 1.27.4 on an Apple M5 Pro. All jobs were eligible with equal ages and priority, one group, no plate requirement and 20 printers including 10 with plate tags. The 300 ms benchmark target yielded a single iteration for the two largest baseline cases. These local measurements exclude network time.

| Jobs | Baseline ms/plan | New ms/plan |
|---|---:|---:|
| 100 | 1.325 | 0.299 |
| 500 | 107.550 | 0.849 |
| 1,000 | 832.392 | 1.735 |
| 5,000 | 109645.195 | 8.929 |

The equivalent preview fixture with complete jobs, one view per phase, four explicit idle passes and a pending refresh had zero writes throughout.

| Phase | Baseline GETs / matches | New GETs / matches |
|---|---:|---:|
| Cold | 11 / 1 | 10 / 1 |
| Idle | 5 / 4 | 1 / 0 |
| 100 inserts | 2 / 1 | 0 / 1 |
| Reconnect | 11 / 1 | 10 / 1 |

TestHourlyRequestBudget separately verifies the production timers. Each of four simulated hours had 88 GETs. Eligible queues had 12 matching calls and empty queues had zero in either mode. TestLiveViewerTraffic checks six simultaneous sockets.
