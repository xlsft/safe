# Operating Safe

**Design draft.** The [fleet example](../examples/fleet/safe.yaml) illustrates these optional settings. They describe the planned CLI and Go API. The JSON Schema checks individual files. The proposed engine must also check references, credentials, normalized paths and provider capabilities.

## Runtime

| Root path | Default | Contract |
| --- | --- | --- |
| `runtime.timezone` | `UTC` | IANA time zone such as `Europe/Moscow`. Reject an unknown zone. Ship tzdata in the image. |
| `runtime.state` | `/var/lib/safe` | Persistent journal, locks, private staging and pending cleanup. |
| `runtime.cache` | `/var/cache/safe` | Disposable repository cache. Losing it must not affect recovery. |
| `runtime.log.level` | `info` | `debug`, `info`, `warn` or `error`. Redact secrets at every level. |
| `runtime.log.format` | `json` | `json` or `text`. Log to stderr and reserve stdout for command results. |

Use absolute, disjoint directories on a private writable volume. Reject the filesystem root, symlink escapes and overlapping paths. Exclude their actual host paths from self-backups. Encrypt the backing disk. Mount aliases in Docker may differ from the paths visible to the source.

Cron and calendar retention use the same zone. Persist instants in UTC. Skip nonexistent wall-clock times and run a repeated local minute once. An interval such as `every: 6h` follows elapsed time. Changing the zone requires reviewing the next retention plan before deletion.

### Reload

On SIGHUP or embedded `app.Reload`, load the entire configuration and includes into a new immutable plan. Validate it and check references before one atomic swap. On failure, report the problem and keep the previous plan intact. Existing captures retain their original plan through cleanup. Recompute future ticks without replaying completed ones. Revoked sharing rights take effect immediately. Never delete history due to reload.

Changing state or cache locations, trust boundaries or an initialized repository layout requires an explicit restart or migration. Reject the whole reload if it contains such a change. Test a malformed include during an active run, repeated reload and a failed cleanup across restart.

## Limits

| Under `limits` | Default | Scope |
| --- | --- | --- |
| `concurrency` | 1 | Positive number of active backup or verification jobs. Global only. One active capture per source. |
| `bandwidth` | Unlimited | Positive whole number followed by `KB/s`, `MB/s` or `GB/s`. Decimal bytes per second. |
| `timeout` | `3h` | Positive whole minutes or hours from admission to publication, including retries. |
| `retries` | 2 | Extra attempts after the initial attempt, integer 0–10. Zero disables retry. |

In `sources.<name>.limits`, omitted fields inherit root values. Timeout and retry count replace their defaults. Bandwidth can only tighten the global rate. With two jobs sharing 50 MB/s and one capped at 20 MB/s their combined allowance stays at most 50 MB/s. Allocate transfer budgets across active rsync, SDK and restic operations, reserving shares before spawning external tools. Limit payload throughput averaged over time. Protocol overhead, disk I/O and recipient downloads are outside this cap. Reject unsupported caps instead of silently running unthrottled.

Reserve a slot and disk capacity before hooks. Enforce one monotonic deadline per admitted job. Permit bounded cleanup even after timeout. Retrying an upload must not run capture hooks again. Transient timeouts, throttling and temporary provider failures use capped exponential backoff with jitter. Configuration, credentials, validation failures and policy holds require intervention. Apply reduced worker counts by draining. Keep verification and destructive maintenance mutually exclusive per repository.
