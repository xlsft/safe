# YAML reference

**Proposed v1.** These are design decisions for review. The examples describe the intended behavior of Safe.

The [editor schema](../safe.schema.json) checks the structure of each file, including partial files. The proposed Go loader would also resolve includes and references, validate cron ranges and check paths after normalization.

## Files

Start with [safe.yaml](../safe.yaml). Split large inventories with [include](../examples/fleet/safe.yaml). The root accepts five keys.

| Key | Value | Default |
| --- | --- | --- |
| `version` | Integer `1`, root only | `1` |
| `include` | Nonempty list of relative files or Go `filepath.Glob` patterns | No includes |
| `targets` | Named sources | Required across the loaded files |
| `stores` | Named S3 destinations | Required across the loaded files |
| `backups` | Named schedules | Required across the loaded files |

Resolve each pattern relative to its file, in sorted order. Reject absolute includes, parent traversal, empty matches, repeated files and cycles. Allow nested includes. Load one YAML document per file. Names match `^[a-z][a-z0-9_]{0,62}$` and are unique within their section across files. Never override duplicate definitions.

Compile the entire configuration before opening connections. Reject unknown keys, duplicate keys, aliases, nulls, empty definitions and broken references. Report file, line, column and field path. For example, `backups.servers.targets[1]: unknown target "devv"`. Offline validation needs no credentials.

## Targets

Give each target exactly one source key. The first two are `server` and `s3`. A new source kind can reuse the same schedules and destinations.

### Server files

| Under `targets.<name>.server` | Meaning |
| --- | --- |
| `host` | Required SSH hostname, address or host alias |
| `user` | Optional SSH user, defaults to SSH configuration |
| `port` | Optional integer 1–65535, defaults to SSH configuration |
| `root` | Absolute directory to copy, default `/` |
| `exclude` | Optional list of distinct absolute paths relative to the selected root, default none. Each excludes the named entry and descendants. No globs. |

Use SSH configuration for identity files, agent and jump hosts. Require a trusted host key. The SSH identity must be able to read the selected tree and its metadata. Do not escalate privileges implicitly.

Copy local filesystems under the root, including separate boot and data partitions. Skip virtual filesystems, volatile mounts, remote mounts and container overlay views. Report skipped mounts and avoid bind mount loops. Preserve ownership by numeric ID, modes, timestamps, hard links, symbolic links, ACLs and extended attributes. Never follow symlinks outside the tree. Reject `..` segments and exclusion of the entire root. A read error fails the target.

### S3 objects

Use the same fields under `targets.<name>.s3` and `stores.<name>.s3`. Only S3 stores are proposed for v1.

| Field | Meaning |
| --- | --- |
| `profile` | Required shared AWS configuration profile. Resolve credentials, region and any custom S3 endpoint outside YAML. |
| `bucket` | Required bucket name without a scheme or path |
| `prefix` | Optional literal key prefix ending in `/`, without a leading slash. Omit for the entire bucket. |

A source needs list and read permissions. Use separate credentials for the destination. Reject a destination that overlaps any source on the same S3 service, even across different profiles. Resolve endpoints and verify separation before writing. For example, a whole-bucket source overlaps every prefix in that bucket.

Each snapshot records the current keys, bytes and object metadata under the prefix. Keep object keys verbatim. Do not copy prior version history, delete markers, incomplete multipart uploads, bucket policies or lifecycle rules. A later deletion or overwrite affects only future snapshots. Restore into a separate empty prefix by default.

## Backups

Each entry under `backups.<name>` defines one schedule. A target may appear in separate entries for different destinations.

| Field | Meaning |
| --- | --- |
| `targets` | Required nonempty list of unique target names |
| `to` | Required store name |
| `cron` | Five numeric cron fields in UTC, for example `"0 2 * * *"`. Supports lists, ranges, steps and wildcards. |
| `every` | Positive whole number followed by `m` or `h`, for example `30m` or `6h`. First run immediately, then at fixed intervals from that first scheduled time. |
| `keep` | Optional retention rules. Omit to retain every successful snapshot. |

Choose exactly one of `cron` and `every`. A schedule with both fails validation. Keep the interval anchor across restarts. Coalesce missed ticks into one run and never overlap runs for the same backup and target.

Snapshot history belongs to the store location, backup name and target name. Renaming a definition starts a new history and leaves the old one intact. Removing a definition never deletes data.

### Retention

Each specified count must be a positive integer. An empty `keep` is invalid. Apply rules per target to completed snapshots, using completion time in UTC.

| Rule | Select |
| --- | --- |
| `last` | Latest N snapshots |
| `daily` | Latest snapshot in each of the last N populated days |
| `weekly` | Latest snapshot in each of the last N populated ISO weeks |
| `monthly` | Latest snapshot in each of the last N populated calendar months |
| `yearly` | Latest snapshot in each of the last N populated calendar years |

Keep the union. With `{last: 8, daily: 30}`, a snapshot can satisfy both rules. Never prune on failure. Respect storage locks and retain all objects referenced by retained snapshots. Only a separate authorized cleanup operation may remove expired data.

## Consistency and recovery

A server snapshot is a file tree. It contains no partition table or boot sector. A live walk can span changes. For a database, point `root` at a stable mounted filesystem snapshot or arrange application quiescence externally. Safe does not implicitly stop services.

An S3 snapshot is a recoverable collection of objects observed during one scan. Concurrent writes prevent a guarantee of a single instant across all keys. Pin object versions where available or use conditional reads. Fail on detected changes that cannot be resolved safely.

Publish a snapshot only after all referenced data and its integrity checks are complete. A failed target leaves its previous snapshots usable and does not cancel independent targets. Report partial failure for the run. Never assume that all targets in a backup share one recovery timestamp.

The archive format, encryption key management and restore commands remain open design decisions. Decide them and test recovery before using Safe with real data.
