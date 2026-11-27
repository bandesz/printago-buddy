# Error handling

Banner copy is one string per failed call, joined in `.error` with `<br>`, in the order the handler reports them. HTTP status of `GET /printers` stays `200`.

| Failure | Banner | Blocks |
|---|---|---|
| `GetPrinters` | `Failed to load printers: ` + cause | none |
| slots | `Failed to load printer slots: ` + cause | none |
| materials | `Failed to load materials: ` + cause | none |
| variants | `Failed to load material variants: ` + cause | none |
| `GetPrintJobs`, `GetPrintJobsByStatus`, or `GetPrintJob` | `Failed to load print jobs: ` + cause | Offline printers stay `offline`. A printer with a non-empty `printingJobId` is `running` with no thumbnail, no filaments, and no progress. Every other online printer is `unmatched` with no thumbnail. |
| `GroupMatching` or `MatchingTroubleshoot`, including a second truncated page | `Failed to match print jobs: ` + cause | Printers that already have a current job keep Flow 2 or Flow 7. Idle online printers render as Flow 5. |
| `GetPrintJobTelemetry` for one job | `Failed to load print progress: ` + cause | That printer keeps its thumbnail and filaments. `.progress` and `.time-left` are absent. A `failed` job stays `error`, and the overlay uses the job `errorMessage` or `Error`. A non-failed current job stays `running`. Other printers keep their own samples. |

A part-assignment error is logged and that job's filament list is empty. No banner line.

`POST /printers/ready` does not render the page. It redirects as `public-surface.md` specifies. The checkbox the operator sees after the redirect is the confirmed-ready value from the following `GET`, so a rejected update leaves the previous value.

`location.reload()` repeats a `?error=` query. Opening `/printers` with no query clears it.
