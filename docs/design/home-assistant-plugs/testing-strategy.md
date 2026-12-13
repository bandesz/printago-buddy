# Testing strategy

The project is a Go daemon. Printer actions are covered by `httptest` and `github.com/dop251/goja` in `internal/web`. This feature uses that style. There is no browser runner and no Phoenix or Ash test skill.

Session tests dial an `httptest` server. They do not open a real Home Assistant. Page tests use a fake `Plugs`. The live-script test drives the toast timer.

UI markup and the live-script behaviour ship in batch 2, together with the route. Batch 1 has no page change.

| Flow | Test |
|---|---|
| Flow 1 steps 1–4, panel omits the plug | `TestPrinterPlugIcons` |
| Flow 1 step 5 | `TestPrinterPlugIcons` live upsert, plus `TestSessionStateChanged` |
| Flow 1 step 6 | `TestPrinterPlugIcons` when status is `connecting` |
| Flow 2 posts without a confirm | `TestLiveScriptPrinterPower` |
| Flow 2 success | `TestPrinterPowerPost` `on` |
| Flow 3 confirm, including a running printer | `TestPrinterPlugIcons` and `TestLiveScriptPrinterPower` |
| Flow 3 success | `TestPrinterPowerPost` `off` |
| Flow 4 toast, grey buttons, no repeat | `TestLiveScriptPrinterPower` and `TestPrinterPlugIcons` |
| Flow 4 direct post | `TestPrinterPowerPost` unreachable |
| Flow 5 | `TestPrinterPowerPost` and `TestLiveScriptPrinterPower` |
| Flow 6 | `TestPrinterPlugIcons` with nil plugs, and `TestPrinterPowerPost` not configured |
| Flow 7 | `TestPrinterPlugIcons` empty store |

`TestLiveScriptPrinterPower` also asserts that a ready-toggle 422 still uses `.error`. `TestPrintersReadyToggle` is not rewritten.

Every row above passed in `go test ./...` at `c6df747`.

A browser pass of `/printers` with Home Assistant unset showed no plug buttons, a hidden empty `#ha-error`, and a detail panel that still has temperatures and the chamber light. The queue page still rendered. Green and blue plugs, confirm, and the toast were not exercised in a browser because `HOME_ASSISTANT_URL` and `HOME_ASSISTANT_TOKEN` were unset. The Go tests above cover those flows.
