# Public surface

The daemon still has no login. Anyone who can open the port can call these routes.

## `POST /smart-queue`

Existing route. Compatibility: **breaking** behaviour. The form is still `enabled=on` or `enabled=off`.

Success means the state file has the new choice and the settings call matched it. Jobs may still have `buddy-hold` or `printer.id`.

- Without `X-Buddy-Inline`: `303` to `/queue`.
- With `X-Buddy-Inline: 1`: `204` and an empty body. The socket shows the new button.

`enabled` any other value: `303` to `/queue?error=invalid%20smart%20queue%20value`, or `422` with that text when the inline header is set. The state file is not written and Printago is not called.

The state file cannot be saved: `303` to `/queue?error=` with `Smart queue update failed: ` plus the cause, or `422` with that text inline. The button stays on the old choice.

The state file is saved and the settings call fails: the same error response. The button shows the new choice. A later poll retries the settings call.

Valid: `POST /smart-queue` with `enabled=off` while the switch is on, the file saves, and the settings call succeeds. Response is `303` to `/queue`. The button reads `Smart queue: Off` while some jobs still have `buddy-hold`.

Invalid: `POST /smart-queue` with `enabled=maybe` redirects to `/queue?error=invalid%20smart%20queue%20value` and does not write the state file or call Printago.

## `GET /queue`

Existing page. Compatibility: **additive**. The confirm text on `#smart-queue-toggle` changes:

- On to off: `Turn off smart queue? Printago automatic matching turns back on now. Printer assignments and park tags clear in the background.`
- Off to on: `Turn on smart queue? Printago stops automatic matching now. Buddy assigns jobs in the background, and a printer starts only after those assignments are saved.`

The page still reads the cached plan and does not update tags.

## Printago call added

`PATCH /v1/print-jobs/tags` with `job.edit.all`.

`SetPrintJobUserTags(ctx, printJobIDs, add, remove []string) error` on `printago.ClientInterface`.

The JSON body is `printJobIds` plus exactly one of `add` or `remove`. The other key is omitted. `tags` is never sent. At most 500 ids. Empty id list, more than 500 ids, both sides set, or neither side set returns an error and does not call Printago.

`printer.id` stays on `PATCH /v1/print-jobs/{id}` via `UpdatePrintJobTags`.

A non-2xx response unwraps to `*printago.APIError` with `Status` set. The error text still starts with `API error ` and the status code.
