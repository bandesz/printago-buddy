# Error handling

The table stays on the last successful rows whenever those rows exist. `#data-status` is the only new signal.

| Failure | What the operator sees | What the store does |
|---|---|---|
| MQTT dial fails or the connection drops | The last table stays. `#live-status` is unchanged. `#data-status` becomes `Data is stale` only after a clock passes its interval. | Apply pauses. The session retries every 5 seconds. A later connect runs a new snapshot. |
| Snapshot generation changes during the REST read | No extra banner. | That snapshot does not write and does not unpause. |
| One snapshot collection fails and that collection has never succeeded | `.error` shows the existing `Failed to load…` line for the first getter that fails. No table. `#data-status` is empty. | The failed collection keeps no rows. Its getter returns the REST error. Other successful collections are stored. |
| One snapshot or refresh collection fails and that collection already succeeded | The last rows stay. No `Failed to load…` banner. `#data-status` waits for the interval. | Previous rows and timestamps stay. |
| Part-assignment fetch fails for one part id during a refresh | Filament lists stay as last stored. | The whole assignment map stays. `restAt` for assignments stays. |
| Entity body is empty, not JSON, the wrong `entityType`, or an unknown `action` | The last rows stay. | The message is logged with the topic and the reason, without the body, and dropped. |
| UPDATE `changes` names an id that is not stored and not in `entities` | That id does not appear. | The id is skipped. |
| `CancelPrintJob` returns an error | The existing `Failed to cancel job: ` banner. The row stays. | The stored job stays. |
| Broker certificate is expired | MQTT still connects. | `InsecureSkipVerify` is true for the MQTT dial only. |

A message that is dropped does not move `mqttAt`. A failed REST call does not move `restAt` or `partBuildAt`.
