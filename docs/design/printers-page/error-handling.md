# Error handling

`GET /printers` stays `200`. The view stops at the first store getter error, in the read order in `architecture.md`. One banner line. HTTP status does not change.

A collection that has succeeded once keeps its last rows when a later refresh fails. The getters then return that copy, and the page takes Flow 11 instead of the rows below.

| Failure | When | Banner | Blocks |
|---|---|---|---|
| `GetPrinters` | Never loaded, and no previous printers view | `Failed to load printers: ` + cause | none |
| slots | Never loaded, printers already read, no previous view | `Failed to load printer slots: ` + cause | none |
| materials | Never loaded, no previous view | `Failed to load materials: ` + cause | none |
| variants | Never loaded, no previous view | `Failed to load material variants: ` + cause | none |
| `GetPrintJobs` or `GetActivePrintJobs` | Never loaded, printers loaded, no previous view | `Failed to load print jobs: ` + cause | Offline printers stay `offline`. A printer with a non-empty `printingJobId` is `running` with no thumbnail, no filaments, and no progress. Every other online printer is `unmatched` with no thumbnail. |
| Any of those getters | A previous printers view exists | that same one line | The previous articles stay. |
| `GroupMatching` or `MatchingTroubleshoot`, including a second truncated page | Match key changed | `Failed to match print jobs: ` + cause | Printers that already have a current job keep Flow 2 or Flow 7. Idle online printers render as Flow 5. The same key does not call matching again. |
| Telemetry miss or a one-job telemetry refresh error | Always | no telemetry line | That printer keeps its thumbnail and filaments. `.progress` and `.time-left` stay absent until a sample with a percent is cached. A `failed` job stays `error`, and the overlay uses the job `errorMessage` or `Error`. Other printers keep their own samples. |

A part-assignment miss logs nothing extra on the page. The store getter returns an empty slice. That job's filament list is empty. No banner line.

`plan.Err`, when non-empty, is the banner on a successful load. It does not remove the blocks.

`POST /printers/ready` does not render the page. With `X-Buddy-Inline: 1` it returns `204` or `422` as `public-surface.md` specifies. Without the header it redirects. The checkbox after a `204` is the held `confirmedReady` on the following frame. A rejected update leaves the previous checkbox.

A `?error=` query is shown on the first response. The first snapshot replaces `#printers-live` and drops that query text unless the snapshot itself has a server banner.
