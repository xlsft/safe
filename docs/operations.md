# Operating Safe

**Accepted design.** The [fleet example](../examples/fleet/safe.yaml) illustrates these optional settings. They describe the planned CLI and Go API. The JSON Schema checks individual files. The proposed engine must also check references, credentials, normalized paths and provider capabilities.

## Runtime

| Root path | Default | Contract |
| --- | --- | --- |
| `runtime.timezone` | `UTC` | IANA time zone such as `Europe/Moscow`. Reject an unknown zone. Ship tzdata in the image. |
| `runtime.state` | `/var/lib/safe` | Persistent journal, locks, pending manifests and pending cleanup. |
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

In `sources.<name>.limits`, omitted fields inherit root values. Timeout and retry count replace their defaults. Bandwidth can only tighten the global rate. With two jobs sharing 50 MB/s and one capped at 20 MB/s their combined allowance stays at most 50 MB/s. Use one shared rate limiter across SSH and S3 payloads, plus a source limiter where configured. Limit payload throughput averaged over time. Protocol overhead, disk I/O and recipient downloads are outside this cap. Reject unsupported caps instead of silently running unthrottled.

Reserve a slot and disk capacity before hooks. Enforce one monotonic deadline per admitted job. Permit bounded cleanup even after timeout. Retrying an upload must not run capture hooks again. Transient timeouts, throttling and temporary provider failures use capped exponential backoff with jitter. Configuration, credentials, validation failures and policy holds require intervention. Apply reduced worker counts by draining. Keep verification and destructive maintenance mutually exclusive per repository.

## Guard

Set `sources.<name>.guard` on a server or bucket. Omit the block to disable thresholds. An unexpected empty selection still requires a review, even on the first run. A server manifest containing only the root directory (`.`) is empty. A selected zero-byte file or empty subdirectory is a real path. A missing mount, unreadable source or incomplete scan always fails capture. Never present partial data as a reviewable successful backup.

| Field | Rule |
| --- | --- |
| `min_size` | Hold when logical bytes before compression and deduplication fall below the specified positive integer in B, KB, MB, GB or TB (decimal). Count file paths or object keys once each and exclude Safe's metadata. |
| `max_deletion` | Hold when the number of previous paths or keys now missing divided by the previous count **exceeds** this whole percentage, 0–100%. Compare exact sets. New files cannot offset losses. |

Two hard links to one 6-byte file contribute 12 bytes to `LogicalBytes` and pass a 10 B minimum. The manifest records 6 bytes of file payload in `Bytes` and stores the other path as a link. `Uploaded` counts newly stored block bytes. The guard and logical byte metric use `LogicalBytes`, falling back to `Bytes` for older receipts. Safe resolves hard links in one pass over the manifest metadata without reading file contents. The index uses 40 bytes per distinct target plus Go map overhead. Trees without hard links skip this pass.

Use the last approved snapshot of this source. On a first run or empty baseline, skip the percentage rule and report it. If an expected baseline cannot be read, fail closed. Changing the source root, bucket prefix or selection rules requires explicit review of the new baseline. A rename counts as a removed path and an added one. The manifest `Count` includes the server root for restore. The deletion ratio excludes it and includes every other selected path, including directories and links. All S3 keys count, even a literal `.`. At a 25% limit, losing one of four paths passes and losing one of three triggers review.

Run guards after cleanup and before publication. For a complete but anomalous capture, store and verify one encrypted candidate, then record a durable hold with its ID, counts and baseline. No normal receipt, hash tag, `latest`, share, successful heartbeat or retention advance. Protect the candidate and baseline from pruning. Pause further runs for this source until review. Other sources continue.

The proposed local commands `safe holds`, `safe approve SOURCE ID` and `safe reject SOURCE ID` require operator access. Approval rechecks the candidate, baseline and source identity under the publication lock and publishes once. Rejection retains the old baseline and releases the candidate for separate maintenance. Both actions are audited. A crashed review must resume without double publication. No anomaly may auto-approve on retry.

## Metrics

Omit `metrics` to disable HTTP. When present, `metrics.listen` requires a host and port (1–65535), for example `127.0.0.1:9090`. Expose only `GET /metrics` with Prometheus text exposition. This is an unauthenticated operator endpoint. In Docker, loopback belongs to the container. For a separate scraper, bind `:9090` only on an isolated network with no public port mapping. Never route it through the download gateway. Embedded hosts may mount a dedicated metrics handler instead.

| Series | Labels | Meaning |
| --- | --- | --- |
| `safe_backup_runs_total` | source, result | Count of completed, failed or held runs |
| `safe_backup_last_success_timestamp_seconds` | source | Unix time of latest approved capture, zero before first success |
| `safe_backup_last_duration_seconds` | source | Duration of the last attempt including cleanup |
| `safe_backup_last_logical_bytes`, `safe_backup_last_uploaded_bytes` | source | Selected logical bytes and new payload bytes sent on the last success |
| `safe_backup_last_reused_bytes` | source | Logical block bytes reused before compression |
| `safe_snapshots`, `safe_holds` | source | Retained snapshot count and unresolved holds |
| `safe_verify_last_success_timestamp_seconds` | store, scope | Last successful partial or full check, distinguished by scope |
| `safe_integration_errors_total`, `safe_integration_dropped_total` | integration | Delivery errors and dropped events |
| `safe_runs_active`, `safe_runs_queued` | none | Current worker pressure |

Keep label values bounded by configuration and fixed enums. Never expose keys, URLs, snapshot hashes or run IDs. Rebuild durable success gauges from receipts after restart. Compute age with `time() - safe_backup_last_success_timestamp_seconds`. Handle zero and missing series separately. Use reused bytes divided by logical bytes for the deduplication ratio when nonzero. Upload volume also reflects compression and cannot measure deduplication alone.

## Verification

Before publishing a receipt, Safe reads back and authenticates the manifest and all referenced payloads, including reused blocks. Budget S3 retrieval costs and job timeouts for reading the entire snapshot even after a small update. Scheduled verification checks for damage after publication.

Preserve `runtime.state/.safe-verify` across restarts. Safe checks each source's receipt history against a durable checkpoint. A missing receipt blocks new captures of that source, verification and prune. Restore the missing records from an independent copy or object history, then run a full verification. A full check cannot erase evidence of a missing snapshot. On upgrade or with fresh state, the first checkpoint covers only the receipts still present. Compare with independent records before resuming maintenance.

Preserve encrypted `.safe-verify/pending-*` journals. If an upload times out after S3 accepts the request, a missing receipt can be temporary. Safe checks the original decision before starting a new one. If the receipt never arrived, run the same source again to retry publication of the prepared snapshot. For a pending approval or rejection, repeat the original decision. A read-only probe can confirm an existing receipt but cannot upload it. Do not remove the journal to unblock pruning.

A checkpoint also protects listings, short tags and `@latest`. On a mismatch, stop maintenance and check the storage provider. You can still [restore a known full ID](recovery.md#on-a-clean-machine) directly. If the initial checkpoint missed older receipts, restore one continuous time range per source at a time and run `safe verify archive --full` between ranges. The original checkpoint must still match after accounting for the added records. Checking history uses memory proportional to the number of receipts, including retired ones.

Use a single writer and persistent state. Safe checks retirement records and all previously inventoried commits again before deleting blocks. Use storage with consistent read and list operations. No checkpoint can identify an object absent from every observation.

Set `stores.<name>.verify.schedule` using the regular schedule syntax and `parts` to an integer from 1 to 256. Both fields are required when enabled. Omission disables scheduled checks. Run at repository scope across all retained histories, protected holds and pinned snapshots. Shared blocks count once per scope.

1. Read receipts, holds and manifest pages, check their authenticity and compare referenced block IDs against the store inventory. Freeze a verification inventory for the cycle and protect it from garbage collection. Report unreadable or missing objects immediately. Newly committed data joins the next cycle.
2. Split distinct blocks deterministically by the first four ID bytes interpreted as an unsigned big-endian integer modulo `parts`. Each run downloads one partition from the store, bypassing local data caches. Authenticate, decompress within bounds, check length and recompute the content ID. Equal numbers of partitions need not mean equal bytes.
3. Persist the cursor after each successful partition. On failure keep the same partition, alert and suspend destructive cleanup for that scope. A network failure indicates incomplete verification. Confirmed corruption also blocks promotion of affected data. No repair, fallback to a different snapshot or deletion is automatic.
4. After all partitions succeed, record complete coverage for that fixed inventory, release its pins and start a new cycle next time. Recheck live references on every run. If the cursor or inventory is lost, restart at part one. Changing `parts` resets the cycle. A successful full check of the affected live scope clears the maintenance hold after an error.

With four parts every Sunday, four successful checks cover the initial inventory once. `parts: 1` reads everything each run. Run `safe verify archive --full` to check all current data immediately. Budget S3 retrieval costs and timeouts. Even a clean full check cannot prove an application starts. Test a clean-host restore separately.

The verification journal records which snapshot receipts completed a cycle. Large inventories use separate pages in the state directory. Run a full check after upgrading from an older journal, if a page is unreadable, or if verification fails, including when the repository cannot be opened.

If a failed verification cannot write a new journal, Safe marks the existing private cursor read-only (`0400`) and syncs it. This preserves the hold across a restart. Repair the directory and free space, then run `safe verify archive --full`. Do not change the cursor permissions by hand. If the volume rejects even permission changes or sync, stop maintenance until the volume is healthy and a full check has succeeded.

Before applying a prune, finish a cycle that includes all current snapshots and resolve all holds. If a new snapshot arrives mid-cycle, run a full check or complete the next cycle. Pruning reads and authenticates the retained payload before retiring snapshots and again before deleting unreferenced blocks after the grace period. Budget for these reads. With no intervening changes, repeat the same prune command after 24 hours to finish collection. Safe records completed collections alongside retirement receipts and retries interrupted deletions.

### Interrupted block deletion

Before a block DELETE, maintenance creates and reads back a unique marker under `v1/deleting/`. Grant maintenance permission to create, read and delete these markers. Writers list this prefix once per nonempty capture. Use a strongly consistent store and one coordinator per repository. Upgrade all writers together, since older versions ignore the markers.

An interrupted request may still reach S3 after a restart. A snapshot that needs the affected block stops with `unconfirmed block deletion` and the marker path. Other blocks remain available. A prune retry cannot clear another request’s marker. More than 4096 distinct pending blocks stop all writes that need data blocks.

Stop writers and maintenance. Confirm with the storage provider that the original request and any retries have finished or were definitively canceled. A HEAD response or a successful retry alone cannot establish this. Only then remove the specific marker named in the error, run `safe verify archive --full` and retry the backup. If the request state remains uncertain, leave the marker in place and use a separate repository. Never expire these markers automatically.

## Disk budget

`limits.disk.max` defaults to 256MiB for total disposable work across concurrent jobs. `limits.disk.reserve` defaults to 512MiB free on each Safe volume. Both accept positive whole MiB or GiB. Keep durable state separate. Never evict keys, pending cleanup or live work. Check available bytes and inodes before hooks and during writes. Reserve capacity atomically across workers. Reclaim stale scratch first. Refuse new work or interrupt safely under pressure, run cleanup and leave the previous snapshot intact.

A small coordinator holds only bounded block buffers, metadata pages and journals. Upload blocks directly to S3. Verify incrementally and restore directly to the requested destination. Use bounded metadata batches or repeated scans when indexes cannot fit. Never spool an entire file, repository or export. User-selected restore destinations require their own capacity. A full restore to the coordinator itself still needs room for the restored files.
