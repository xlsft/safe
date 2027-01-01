# Independent integrations

**Accepted contract.** The engine publishes typed events. Each named entry under `integrations` selects one adapter. An installation may omit them all, configure several instances of one adapter or replace one without touching the others. Use the [fleet YAML](../examples/fleet/safe.yaml) as a complete example.

| Adapter | Required fields | Behavior |
| --- | --- | --- |
| `telegram` | `token` secret reference, `chat` quoted numeric ID, sibling `events` | Send a compact plain-text status to one chat |
| `webhook` | HTTPS `url`, sibling `events` | POST a versioned JSON event. An optional `token` secret supplies bearer authentication. |
| `heartbeat` | Secret reference `url`, interval `every` in minutes or hours | Independently ping an external HTTPS dead-man monitor. No event list. |

Use [secret references](recovery.md#keychain). Validate the resolved destination, restrict outbound access at deployment and reject redirects. A webhook URL contains no credentials, query or fragment. Never expose provider responses or tokens in an error. The heartbeat measures scheduler liveness only. The external monitor must alert if several expected pings never arrive. A healthy heartbeat cannot clear a stale-source alert.

## Event delivery

Select a nonempty set of distinct event names. Deliver only matching events. Each event carries a version, stable event ID, timestamp, kind, optional source or store, opaque run ID, byte totals and a bounded reason code. Never include paths, secrets, object keys, share links or command output.

- `completed` follows publication. `failed` follows exhausted retries. An offline parent before capture leaves the scheduled run pending without recording a failure for each admission attempt. `held` indicates a pending guard decision. `cleanup_failed` requires immediate intervention even if capture also failed.
- `expired` fires once when a scheduled backup has no approved receipt by its scheduled time plus the source timeout, including the first expected run. A new approved backup closes the incident with `recovered`. Deduplicate repeated failures within an incident. An old approved candidate cannot satisfy a newer missed occurrence.
- `verify_failed` and `verify_recovered` track repository health separately. `recovery_failed` reports an unsuccessful emergency bundle update using the last working integration configuration. If export fails during startup, Safe gives alert subscribers up to five seconds to drain their queues before returning the startup error. Heartbeat stays off and undelivered messages remain queued.

Safe stores up to 256 queued events per adapter under the state directory. If the queue fills, a separate journal per adapter retains pending `expired` and `recovered` events across restarts. Repeated incidents for one source coalesce while delivery is blocked, preserving the first pending expiry and the latest status. A slow webhook cannot delay snapshot publication, Telegram or heartbeat delivery. Use independent deadlines, capped backoff with jitter, provider retry hints and event IDs for duplicate handling. A crash can repeat a delivery. If a queue fills, coalesce repeat incidents, report drops locally and expose queue health. Never rerun a backup because a notification failed.

For Telegram HTTP 429 responses, Safe honors `parameters.retry_after` from the response body. If an HTTP Retry-After header is also present, the longer delay wins.

Safe records the provider’s `Retry-After` deadline per integration name, including heartbeat, across restarts and subscription changes. Keep the same name when editing a subscription. Queued events also carry the deadline in their filename if scratch space runs out. A heartbeat has no queue and can lose its deadline on restart if the state write fails. Keep filenames and event contents together. Before dispatch, Safe records a provisional cooldown of 5 minutes and 10 seconds. If that rename fails, it defers dispatch. If storage becomes completely read-only during the request, the provisional deadline survives a restart, but a longer deadline received after the failure may be lost.

The CLI constructs adapters from trusted configuration. Embedded hosts may subscribe to the same events without enabling network adapters. Validate each adapter in isolation. If a provider goes offline, the rest of the plan continues. Test lost acknowledgments, queue overflow, a dead scheduler with no process left to alert and recovery after restart.
