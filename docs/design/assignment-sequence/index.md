# Assignment sequence

> [Event-driven Smart Queue](../event-driven-queue/) supersedes the sections on poll timing, assignment ordering and plate tie-breaking throughout this design.

One smart queue plan chooses the job for each printer. A `build_plate_*` tag does not block that choice. When several printers are equal, the plan prefers the printer whose plate tag matches the job. `/queue` and `/printers` show that plan. Each assigned pair has the same setup number on both pages.

`user-flows.md` is the behaviour contract. If another file disagrees with it, this index and `user-flows.md` win, then the other file is updated to match.

This design supersedes [printers-page](../printers-page/) decision 5. The printer page no longer previews the earliest pending job on every compatible printer, and it no longer calls group matching to choose the next job. It also supersedes the [smart-queue](../smart-queue/) rule that a failing `build_plate_*` comparison removes the edge. `Edges` stays the strict check. `BuildPlan` uses `PreviewEdges`.

Tag writes, publish timing, and the ready gate stay with [smart-queue-reconcile](../smart-queue-reconcile/). While the switch is on, rows are published only after that plan's reservations succeed. While the switch is off, the plan is published without waiting for tag clears, and `buddy-hold` and `printer.id` are still cleared.

## Implementation status

**Status:** complete

## Read this first

| File | What it decides |
|---|---|
| [user-flows.md](user-flows.md) | What the operator sees, in order |
| [tasks.md](tasks.md) | Batches, tests, acceptance, verify commands |

## Problem

The queue and the printer page do not show the same next job. With smart queue on, the printer card uses the published plan, and a build-plate mismatch keeps that printer out of the plan. With smart queue off, the card shows the earliest compatible job on every idle printer that can run it. The operator changes plates by hand, then sets the plate tag and marks the printer ready, so a plate tag should not decide whether a printer can take the job. The operator also needs one sequence to follow on both pages when the switch is off.

## Decisions

1. **One plan.** `BuildPlan` is the assignment both pages read. The printer page reads assigned rows whether `Enabled` is true or false. A nil snapshot still means the plan has not been published.
2. **Plate tags do not block.** `BuildPlan` takes printer tags and selects printers with `PreviewEdges`. A failing comparison whose key starts with `build_plate_` is ignored. A failing `user.tags` comparison is ignored when the requirement is an `&=` list and every token the printer lacks starts with `build_plate_`. A missing nozzle token still refuses the printer. `Edges` is unchanged.
3. **Equal printers prefer a matching plate.** After the weight matching, the matched jobs are paired again on the same eligible printers. The new pairing keeps every job the weight matching assigned, and leaves every unmatched job unmatched. It maximizes how many of the job's plate tokens sit on the chosen printer. One extra matching token outweighs which job is earlier. When the weight matching already has that best plate score, its printers stay. The earlier job gets the plate printer only when two pairings share that best score.
4. **Setup numbers live on the row.** `Row.Order` is `0` when the row is not assigned. Assigned rows are numbered from 1 in lane order: prioritized normal, normal, prioritized low, low. Inside a lane the older `createdAt` is first, then the smaller job id. Both pages show that stored number. They do not compute a second sequence.
5. **The queue cell shows the number and the printer.** An assigned row renders `N · PrinterName`, with a middle dot and spaces. The digits sit in `#assignment-order-{jobID}`. A grouped row lists one line per assigned copy, sorted by ascending `N`.
6. **The printer card shows the digits with the next job.** An idle online printer whose plan row is assigned shows that job and `#assignment-order-{printerID}` with the same digits. The number sits at the top right of that job's thumbnail. A printer that is not showing that next job has no number.
7. **Pins use this plan.** While the switch is on, `printer.id` is the printer `BuildPlan` chose, including a pair whose only mismatch was a build-plate tag. The print starts once that printer is ready. While the switch is off, this plan is shown and tags are still cleared.

## Assumptions

- A plate token is a comparison key that starts with `build_plate_`, or an `&=` token of `user.tags` that starts with `build_plate_`. The group's representative checks supply the tokens for every member.
- The printer's score for a job is how many of those distinct tokens occur in its `Tags`. A job with no plate token scores every printer at 0.
- When two pairings share the best plate score, the earlier job gets the plate-matching printer. Earlier means the lane order in decision 4, then older `createdAt`, then the smaller job id. A pairing that does not raise the plate score does not move a job off the printer the weight matching chose.
- `user.tags` that is not an `&=` list is not a plate exception and not a plate token source.
- A comparison key `build_plate` without the trailing underscore is not a plate token. `PreviewEdges` already refuses that key.
- The assignment signature already includes printer tags and checks. A plate-tag change still recomputes the plan. This design does not add a signature field.
- Half-life, prioritize marks, low-priority skip, merged children, and unreadable `createdAt` stay as smart queue defines them.
- A failed scheduler pass keeps the previous rows and sets `plan.Err`. Both pages show that error text. They do not invent numbers for rows the published plan does not have.
- A nil plan renders `Calculating…` on the queue and no next job on the printer card.
- `PrinterName` empty still falls back to the printer id, after the number: `1 · {id}`.
- The best-matching printers column stays while the switch is off and stays hidden while the switch is on.
- The operator changes the plate and the plate tag before marking the printer ready. A printer that is already ready can start while its plate tag still names the previous plate.

## Non-goals

- `Edges` does not start ignoring build-plate tags.
- The printers page does not call group matching or troubleshoot to choose the next job.
- No second plan is published beside `BuildPlan`.
- The number is not a Printago queue position and is not written to Printago.
- Buddy does not change a printer's build-plate tag.
- The best-matching printers column is not removed and does not gain the setup number.
- A busy or offline printer does not show a next job. `available` still removes that printer from the graph.

## Public surface

no public surface change

## Architecture

`publishRecomputed` already builds one plan from the pass's jobs, printers, and groups. It passes `PrinterTags`, a map of printer id to that printer's `Tags`, into `PlanInput`. `edgePrinters` calls `PreviewEdges` with those tags instead of `Edges`.

The weight matching is unchanged: lanes, age weight, and prioritize. Its result is the set of matched jobs. A second matching then assigns only those jobs, on the same `PreviewEdges` printers. An edge's plate score is the count above. The second matching's objective is that score. A rank bonus smaller than one token breaks ties toward the earlier job. Every job matched in the first pass stays matched, because every real edge beats leaving the job unmatched.

`BuildPlan` then sets `Row.Order` from the final pairs. `cloneRows` copies the struct, so `Order` is part of the published snapshot. `TagDiff` reads `PrinterID` and `Status` and ignores `Order`.

`assignmentLabel` returns `N · Name` when `Order` is greater than 0. `noteAssignment` treats that whole string as the printer line. `NextJobs` uses assigned rows from any non-nil plan, including `Enabled` false, and does not walk preview edges. The printers handler stops calling `previewGroups` for the next job. A non-empty `plan.Err` remains the banner.

## Testing

Go tests already cover `BuildPlan`, `PreviewEdges`, the queue assignment cell, and `NextJobs`. Batch 1 extends `plan_test.go`. Batch 2 extends `queue_page_test.go` and `printers_page_test.go`. The map from each flow to a test is in [tasks.md](tasks.md).

## Batches

1. **The plan** — **Status:** done. Plate tags do not block, equal printers prefer a matching plate, and `Row.Order` is set.
2. **Both pages** — **Status:** done. The queue cell and the printer card show the setup number, and the printer page reads the plan while the switch is off.

## Production checks

### 1. Graceful shutdown

N/A — this design adds no process. The scheduler poll and its existing deadlines stay as smart-queue-reconcile specifies them.

### 2. Eventual consistency

Both pages read the published snapshot. While the switch is on, a plan is published only after that plan's reservation writes succeed, so the number names a pair that has been pinned. While the switch is off, the plan is published before tag clears finish; the numbers are the pairs to follow, and a job can still carry an old `printer.id` until the clear pass reaches it. A failed pass keeps the previous rows and sets `plan.Err`. It does not drop a published pair and it does not publish a printer that the pass did not assign. Two overlapping passes: the generation check already discards the stale pass before publish.

### 3. Caching

N/A — no new cache. `Row.Order` is stored on the existing plan snapshot, which remains one plan bounded by the pending job count and is replaced on publish.

### 4. Concurrency

`BuildPlan` stays a pure function. The plate pass and the numbering run inside it, before any Printago call, and they do not take a lock. Tag writes stay on the existing pass, which is idempotent for a given plan: the same `printer.id` written twice is the same desired map. `Order` is not written to Printago.

### 5. Dependency boundaries

`BuildPlan` remains a pure function of `PlanInput`. Tests call it without a scheduler or an HTTP client. The pages read `Snapshot` as they do now.
