# YAML reference

**Accepted design for v1.** The examples describe the intended behavior of Safe.

The [editor schema](../safe.schema.json) checks the structure of each file, including partial files. The Go loader also resolves includes and references, validates cron ranges and checks paths after normalization.

## Files

Start with [safe.yaml](../safe.yaml). Split large inventories with [include](../examples/fleet/safe.yaml). The following root keys form a complete plan.

| Key | Value | Default |
| --- | --- | --- |
| `version` | Integer `1`, root only | `1` |
| `include` | Nonempty list of relative files or Go `filepath.Glob` patterns | No includes |
| `share` | Optional [download policy](sharing.md), root only | Disabled |
| `runtime` | Optional [process settings](operations.md#runtime), root only | UTC and local defaults |
| `limits` | [Resource budget](operations.md#limits), root only | One worker |
| `keychain` | Optional [encrypted secrets](recovery.md#keychain), root only | Use default paths on demand |
| `recovery` | Optional [offline recovery](recovery.md#loss-of-the-coordinator), root only | Manual recovery material |
| `integrations` | Named [independent integrations](integrations.md), may be split across includes | None |
| `metrics` | [Private Prometheus endpoint](operations.md#metrics), root only | Disabled |
| `node` | Optional [network identity and listener](network.md), root only | Disabled |
| `receive` | Incoming allowlists and store mappings, root only | Disabled |
| `sources` | Named sources | Optional on a network node |
| `stores` | Named S3 destinations | Required for local destinations |

Resolve each pattern relative to its file, in sorted order. Reject absolute includes, parent traversal, empty matches, repeated files and cycles. Allow nested includes. Load one YAML document per file. Names match `^[a-z][a-z0-9_]{0,62}$` and are unique within their section across files. Never override duplicate definitions.

Compile the entire configuration before opening connections. Reject unknown keys, duplicate keys, aliases, nulls, empty definitions and broken references. Report file, line, column and field path. For example, `sources.web.to: unknown store "archve"`. Offline validation needs no credentials.

## Sources

Choose exactly one input for each source, either `server` or `s3`. Set `to`, `schedule` and optional `tags` and `keep` alongside the input. Each source runs independently.

### Server files

Choose exactly one access method. Use `server: {local: true}` to read files on the machine running Safe, or set `server.host` for SSH. Even a hostname that resolves to this machine uses SSH. A missing host never implies local access.

| Under `sources.<name>.server` | Meaning |
| --- | --- |
| `local` | Literal `true` for direct reads. Cannot be combined with `host`, `user` or `port`. |
| `host` | SSH destination, either `host` or `user@host`. The host can be a hostname, IP address or SSH alias. |
| `user` | Optional SSH login for a bare host. Omit when using `user@host`. If neither specifies a user, SSH selects one. |
| `identity` | Optional [secret reference](recovery.md#keychain) for one SSH key. Invalid with local access. |
| `port` | Optional integer 1–65535, defaults to SSH configuration |
| `root` | Absolute directory to copy, default `/` |
| `hooks` | Optional commands around capture. Omit to run neither. See [capture hooks](#capture-hooks). |
| `mounts` | Optional list of required Linux mount points relative to the selected root, e.g. `[/data, /srv]`. Use `[/]` when the root itself must be mounted. |
| `include` | Optional nonempty list of distinct paths anchored at the selected root. Omit to take the entire tree. |
| `exclude` | Optional nonempty list of distinct paths to omit from the selection. Defaults to no additional exclusions. |

Match a file or a directory and its descendants at path boundaries. With `root: /host`, `include: [/srv]` and `exclude: [/srv/logs]`, Safe reads `/host/srv/data`, skips `/host/srv/logs` and still includes `/host/srv/logstash`. Walk necessary ancestors without including their siblings. Do not follow symlink components to resolve filters. Missing explicit includes fail the run. An absent exclusion is harmless.

Exclusions win regardless of order. Reject relative paths, traversal, globs and a selection entirely masked by exclusions. Apply mandatory mount and self-exclusion rules even when explicitly included. The top-level `include` loads YAML files and is independent of these filters.

On Linux, Safe records selected mount boundaries in the root entry. A change during the walk fails capture. A boundary missing since the previous successful capture of the same selection fails publication, even if the underlying directory exists. For a planned removal, change the selection explicitly and review the held snapshot. The first capture and upgrades from older snapshots have no baseline. Specify `mounts` to require volumes from the first run. Upgrade SSH readers and network peers together. The check observes mount paths in the reader's namespace and cannot identify a replacement disk mounted in the same place.

Only visible mount points count. Local planning and capture log the number of skipped mounts and up to 16 paths relative to the selected root, each limited to 256 characters. SSH capture requires an updated reader for this diagnostic. An oversized root entry may omit the preview.

Local reads use the process identity and mount namespace. In a container, mount the intended host tree read-only and use an explicit root such as `server: {local: true, root: /host}`. An exclusion of `/var/tmp` then skips `/host/var/tmp`. Check the mount before scanning. The container's own root is a different tree.

For example, `server: {host: backup@dev.example.org, port: 2222}` connects as `backup`. Set the port separately. Reject a login supplied twice, even if both values match. Never embed passwords or private keys in the destination.

Safe treats `host: backup@dev.example.org` and `{host: dev.example.org, user: backup}` as the same source. Changing the configured login triggers a `selection_changed` hold. Safe cannot detect login changes made only in the SSH client configuration.

**Upgrading from v0.2.0.** Snapshots created with a separate `user` field omitted the login from their selection fingerprint. Expect a one-time hold on the next capture for these sources. Verify the remote account and selected files before approving the snapshot. Existing `user@host` fingerprints stay unchanged.

`safe plan` checks an explicit `server.identity` locally without opening an SSH connection. For SSH sources with hooks, allow the remote shell to check the configured executables with `test -f` and `test -x` before running either hook. Resolve pending cleanup with the original source and hook settings before replacing or removing a source.

Use SSH configuration for identity files, agent and jump hosts. Require a trusted host key. The SSH identity must be able to read the selected tree and its metadata. Do not escalate privileges implicitly.

Copy local filesystems under the root, including separate boot and data partitions. Skip virtual filesystems, volatile mounts, remote mounts and container overlay views. Report skipped mounts and avoid bind mount loops. Never follow symlinks outside the tree. Reject `..` segments and exclusion of the entire root. A read error fails the source.

### File metadata on restore

| Attribute | Linux | macOS |
| --- | --- | --- |
| File and directory names | Raw bytes, including non-UTF-8 names | Names accepted by the destination filesystem |
| Numeric owner and group, file and directory mode | Preserved | Preserved |
| Hard links, including links to symlinks | Preserved | Preserved |
| Symlink targets and permissions | Requires mode 0777 | Preserved |
| Modification time | Includes dangling symlinks | Includes dangling symlinks |
| Extended attributes | As exposed by the filesystem | As exposed by the filesystem |
| Access control lists | POSIX ACLs exposed as extended attributes | Native macOS ACLs, checked after writing |

Use v0.4.0 or later for capture and restore when multiple names share a symlink inode. Older snapshots recorded each name as a separate symlink.

Safe preserves extended attribute names and values byte for byte. Upgrade senders, receivers and restore tools to v0.3.2 or later before capturing non-UTF-8 attribute names. Older readers reject entries containing such names. Files with ordinary attribute names keep the original encoding. An upgrade cannot recover bytes already replaced in older captures.

Timestamp precision depends on the destination. Safe does not archive access, creation or status-change times. Restore fails if it cannot apply recorded metadata. Restore entries with Linux POSIX ACLs on Linux and entries with native macOS ACLs on macOS. Check the destination account and group mappings before granting access. Older snapshots without recorded macOS ACLs cannot recover those rules.

Capture supports up to 5 MiB of extended attribute names, separators and values per inode. Encoded entry metadata must fit in 7 MiB. This includes macOS resource forks. For metadata larger than 4 MiB, upgrade both ends of SSH and network transfers to v0.4.2 or later. Safe stops the capture on overflow.

### Capture hooks

Only `sources.<name>.server.hooks` accepts `before` and `after`. Supply one or both. Each is one nonempty list of strings, starting with an absolute executable path followed by literal arguments. Use an operator-managed script for multiple steps. Safe provides no shell expansion or implicit privilege escalation. Treat configurations and includes as executable, trusted input.

```yaml
server:
  host: backup@db.example.org
  root: /mnt/db-snapshot
  hooks:
    before: [/usr/local/sbin/prepare-backup, database]
    after: [/usr/local/sbin/finish-backup, database]
```

The operator installs these example programs. The proposed runner requires `--allow-hooks` or the embedded equivalent to enable them. SSH hooks run as the SSH user on the source host. Local hooks run in Safe's own process environment, including its container boundary. A read-only host mount grants no host command execution. Hooks receive a minimal environment without repository or cloud secrets.

Local hooks inherit a lock on file descriptor 3. Keep that descriptor open through the foreground command and its children. This lets a replacement worker detect an unfinished hook after the previous worker exits unexpectedly. Once the process exits, retry cleanup before resuming capture.

Keep local hooks in the foreground and in the process group Safe creates for them. On cancellation Safe terminates the group and waits for it to exit before starting `after`. If a process remains, Safe keeps the cleanup journal. Check the service and the reported process group before retrying `safe cleanup`. A detached process or a remote command can outlive cancellation.

1. Preflight credentials, capacity, executable access and the destination. Record the pending cleanup durably before attempting `before`.
2. Run `before`, validate the resulting root and capture files to the encrypted store in bounded chunks. A nonzero exit, timeout or lost SSH session fails capture.
3. Attempt configured `after` even after a partial `before`, failed copy or cancellation. Run it with an independent deadline after the last source read and before publishing the snapshot. Network stalls can prolong capture. Prefer hooks that mount a stable snapshot to stopping writers for the entire upload. If it fails, block new runs for the source, alert and require successful cleanup. Never publish that attempt.
4. A killed process cannot guarantee immediate cleanup. Retry outstanding cleanup on restart. Commands must tolerate repeated execution and preserve services already stopped before the run. For downtime-sensitive services arrange a separate on-host recovery timer before stopping them.

The example assumes a prepared mount. Its preparation script must verify the expected mount and fail if absent. For a live database, prefer a short filesystem snapshot operation over keeping writers stopped for an entire transfer.

### S3 objects

Use these shared connection fields under `sources.<name>.s3` and `stores.<name>.s3`. Only S3 stores are proposed for v1.

| Field | Meaning |
| --- | --- |
| `profile` | Required shared AWS configuration profile. Resolve region and endpoint here. Use profile credentials only if `credentials` is absent. |
| `credentials` | Optional [secret reference](recovery.md#keychain) for a dedicated S3 credential set. |
| `bucket` | Required bucket name without a scheme or path |
| `prefix` | Optional literal key prefix ending in `/`, without a leading slash. Omit for the entire bucket. |

Only an S3 source accepts `include` and `exclude`. Each is an optional nonempty list of distinct literal prefixes relative to `prefix`, with the same slash rules. Omit `include` for all keys and `exclude` for no exclusions. Exclusions win. Reject a fully masked selection. Never normalize keys as filesystem paths. For example, `prefix: app/`, `include: [media/, docs/]` and `exclude: [media/tmp/]` select `app/media/a.jpg` and `app/docs/a.pdf` while skipping `app/media/tmp/a.jpg`. Overlapping includes never duplicate objects.

A source needs list and read permissions. Use separate credentials for the destination. Reject a destination that overlaps any source on the same S3 service, even across different profiles. Resolve endpoints and verify separation before writing. For example, a whole-bucket source overlaps every prefix in that bucket.

Each snapshot records the current keys and bytes under the prefix. Safe preserves user metadata, `Content-Type`, `Content-Disposition`, `Content-Encoding`, `Content-Language`, `Cache-Control`, `Expires` and `x-amz-website-redirect-location` for both single and multipart restores. Older snapshots can restore only the headers they recorded.

Safe stores ordinary S3 headers and user metadata as JSON objects. A map with non-UTF-8 bytes uses an array of base64 name and value pairs. Upgrade senders, receivers and restore tools together before taking such snapshots. Older readers cannot decode the new representation. An upgrade cannot recover bytes lost before capture.

Keep object keys verbatim. Do not copy prior version history, delete markers, incomplete multipart uploads, bucket policies or lifecycle rules. A later deletion or overwrite affects only future snapshots. Restore into an empty prefix outside all configured archives and S3 source selections. Safe compares bucket names and literal prefixes across profiles. A prefix excluded from every source in that bucket is eligible.

On a changed object or an interrupted GET, Safe can restart the whole S3 capture within the retry and timeout limits. For restores, allow `s3:GetObject` at the destination. Safe reads each object back and compares its size and SHA-256 against the restored stream. Budget for this additional read. A failed check leaves the written objects in place for inspection. Choose a new empty prefix for another attempt.

## Repository settings

Each `stores.<name>` requires an S3 connection and a `repository` block. An optional [verify](operations.md#verification) block schedules data reads per store. The connection supplies access to the bucket. The repository identity opens an encrypted key envelope independently of S3 authentication.

| Under `stores.<name>.repository` | Meaning |
| --- | --- |
| `block` | Size of new blocks in this store. Choose `1MiB`, `2MiB`, `4MiB`, `8MiB` (default), `16MiB`, `32MiB` or `64MiB`. Smaller blocks reduce working memory and increase S3 requests. |
| `deduplication` | `store` (default) shares one repository across sources. `source` creates a separate repository for each source. |
| `compression` | `auto` (default), `off` or `max`. Changes apply to new writes. Existing data stays readable. |
| `identity` | Required [secret reference](recovery.md#keychain) to an age X25519 private identity for the repository. Reject empty or unreadable secrets before capture. |

Deduplication is always active within a repository. Scope selects the repository layout. All sources sharing a repository share its access boundary. Use separate stores, credentials and passwords for independent trust domains. Encryption stays on even when compression is off. Keep an independent recovery identity outside the coordinator.

Choose scope at initialization. A scope change requires a new location and an explicit migration. Never initialize an empty history on mismatch. See the [native Safe format](architecture.md#safe-v1-in-s3) for object layout and compatibility.

## Scheduling and storage

Each `sources.<name>` entry has one destination and one schedule. To copy the same input to two destinations, define two sources with distinct names.

| Field under `sources.<name>` | Meaning |
| --- | --- |
| `to` | Named local store or `{parent: NAME}` for a [network receiver](network.md) |
| `schedule.cron` | Five numeric cron fields in `runtime.timezone` (default UTC), for example `"0 2 * * *"`. Supports lists, ranges, steps and wildcards. |
| `schedule.every` | Positive whole number followed by `m` or `h`, for example `30m` or `6h`. First run immediately, then at fixed intervals from that first scheduled time. |
| `limits` | Optional [per-source limits](operations.md#limits) for bandwidth, timeout and retries. |
| `guard` | Optional [anomaly checks](operations.md#guard) for the selected files or keys. |
| `tags` | Optional positive integer. Expose hash tags for the newest N successful snapshots of this source. Omit for all retained snapshots. |
| `keep` | Optional archive retention rules. With neither field, retain all successful snapshots. |

Require exactly one of `schedule.cron` and `schedule.every`. Keep the interval anchor across restarts. Coalesce missed ticks into one run and never overlap runs for the same source.

The store location and source name identify a snapshot history. Changing the schedule or retention policy preserves that history. Renaming the source or moving to a different store location starts a new history. Removing a definition leaves existing data intact.

### Snapshot selectors

Each source has exactly two kinds of tag. Safe generates both. The YAML only sets the size of the hash tag window, for example `tags: 30`. Custom tag names, templates, lists, zero and negative counts are invalid.

| Selector | Meaning |
| --- | --- |
| `gitlab@latest` | Alias of the newest successful hash tag. It costs no extra slot. |
| `gitlab@91c8f0a94e21` | A specific snapshot, identified by its Safe manifest ID prefix. |

Use the full snapshot ID internally. Display at least 12 lowercase hexadecimal characters, extending to disambiguate. Never reuse a displayed short tag for a different ID within that source. Keep an issuance ledger of reserved prefixes in the store, including retired tags. A retired or ambiguous short tag fails closed. An exact full ID can address any retained snapshot of the same source, including one archived outside the tag window. Only authorized operators can resolve these references. A tag alone grants no access.

Order committed receipts by completion time, breaking ties by full ID. Compute `latest` and the visible window together. Before the first success, `latest` is absent. Failed runs, duplicate receipts and incomplete uploads cannot advance the window. New snapshots from other sources never affect it. Resolve a download once to the full ID before preparing the export.

With `tags: 2`, after successes A, B and C, the tagged snapshots are C and B, and `latest` points to C. A becomes eligible for a separate cleanup unless protected by `keep` or an active operation. A prepared download of A keeps its original bytes until revocation or expiry. Reducing the count changes visibility immediately. It never directly deletes repository objects.

### Retention

Each specified count must be a positive integer. An empty `keep` is invalid. Apply rules per source to completed snapshots, using completion time in `runtime.timezone` (default UTC).

| Rule | Select |
| --- | --- |
| `last` | Latest N snapshots |
| `daily` | Latest snapshot in each of the last N populated days |
| `weekly` | Latest snapshot in each of the last N populated ISO weeks |
| `monthly` | Latest snapshot in each of the last N populated calendar months |
| `yearly` | Latest snapshot in each of the last N populated calendar years |

Keep the union of the hash window (when configured) and all specified rules. If only `keep` is set, it determines retention. With `{last: 8, daily: 30}`, a snapshot can satisfy both rules. Never prune on failure. Respect storage locks and retain all objects referenced by retained snapshots. Only a separate authorized cleanup operation may remove expired data.

## Consistency and recovery

A server snapshot is a file tree. It contains no partition table or boot sector. A live walk can span changes. For a database, point `root` at a stable mounted filesystem snapshot or arrange application quiescence externally. Use [explicit hooks](#capture-hooks) for preparation and cleanup. Safe never stops services on its own.

An S3 snapshot is a recoverable collection of objects observed during one scan. Concurrent writes prevent a guarantee of a single instant across all keys. Pin object versions where available or use conditional reads. Fail on detected changes that cannot be resolved safely.

Publish a snapshot only after all referenced data and its integrity checks are complete. Report failures per source. A failed run leaves earlier snapshots usable. Other sources continue on their own schedules.

The [architecture proposal](architecture.md) covers streaming, repository publication and clean-machine recovery. Test recovery before using Safe with real data.
