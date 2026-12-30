# How Safe runs a backup

**ADR 001 · Proposed · 2026-12-30.** Review this design before implementing the Go service. Commands below describe the intended CLI. The [configuration reference](configuration.md) defines the YAML.

## The recovery requirement

An operator with a clean Linux machine, a store address, recovery credentials and a snapshot ID must be able to recover a tree or a bucket after losing the scheduler, its configuration and every source server. Test this before relying on a single scheduled run.

Start with one operator, four Linux servers, several S3 buckets and one independent S3 destination. Each source has one schedule and one recovery history. A file tree requires an installed OS or a mounted replacement filesystem for recovery. It omits the partition table and boot sectors.

## Docker and embedded Go

The primary distribution is a versioned multi-architecture image at `ghcr.io/xlsft/safe` for Linux amd64 and arm64. Publish the Go module `github.com/xlsft/safe` from the same release tag. Neither artifact exists yet.

The image bundles Safe, OpenSSH, rsync, a pinned restic CLI and CA certificates. Ship a read-only root filesystem, a private writable state volume, read-only configuration and separate secret mounts. Validate tool capabilities at startup. Pin deployed images by digest. Do not expose a network listener, mount the Docker socket or grant privileged mode by default.

An optional [download gateway](sharing.md) uses a separate process from the same image. Only the gateway receives public traffic.

The host running Docker can itself be an SSH source. This is the simplest approach for host-side hooks. For direct access, bind the intended tree under `/host`, set `root: /host`, validate [recursive read-only mounts](https://docs.docker.com/engine/storage/bind-mounts/) and fail closed on missing mounts or unreadable files. A process inside a container cannot assume its root is the host. Exclude the state volume's backing path, mounted secrets, active sockets and caches from self-backup. If their locations cannot be established, refuse capture until the operator supplies safe paths. A read-only mount can still disclose all readable host credentials.

### Proposed public API

```go
cfg, err := config.Load("safe.yaml")
if err != nil {
    return err
}
app, err := safe.Open(ctx, cfg, safe.Options{})
if err != nil {
    return err
}
defer app.Close()
return app.Serve(ctx)
```

`app.Reload(ctx, cfg)` replaces the plan using the same checks as SIGHUP. `Open` validates options and injects dependencies. It never starts timers, runs hooks or creates a repository. A host application can call `app.Run(ctx, "web")` directly without starting `Serve`. CLI commands and Go methods return the same typed run IDs, snapshot IDs and errors. An embedded application still needs compatible executables and storage. It can provide credential resolvers and an event sink without setting process-global environment variables. Require an explicit opt-in (`--allow-hooks` or `Options.AllowHooks`) for trusted configurations. Reject configured hooks when disabled.

| Proposed CLI | Go entry point | Effect |
| --- | --- | --- |
| `safe validate` | `config.Load` | Compile offline |
| `safe plan web` | `app.Plan` | Inspect access and mount selection without hooks or writes |
| `safe init archive` | `app.Init` | Create expected repositories explicitly |
| `safe serve` | `app.Serve` | Run schedules until canceled |
| `safe run web` | `app.Run` | Run a named source once |
| `safe snapshots archive` | `app.Snapshots` | List committed histories, including retired sources |
| `safe verify archive` | `app.Verify` | Check repository integrity |
| `safe restore archive ID --into /recovery` | `app.Restore` | Restore into an empty tree or explicit S3 destination |
| `safe prune archive` | `app.Prune` | Preview retention. Require an explicit apply option and maintenance credentials for deletion |

Recovery commands accept a store-only recovery descriptor and need no source login. Normal scheduling requires both stores and sources.

## One coordinator

Run a single Go process. Use the same runner for scheduled and manual jobs. No control plane, database service or persistent agent on source hosts is required.

```text
safe.yaml + includes
       |
  compile plan ----> validate / plan
       |
  scheduler or run ----> per-source lock + bounded queue
                                  |
                   +--------------+--------------+
                   |              |              |
               local tree     SSH tree        S3 prefix
                   |              |              |
                   +------- private staging -----+
                                  |
                          repository writer
                                  |
                       offsite S3 repository
                                  |
                       list / verify / restore
```

Use one active coordinator per store. A local lock covers the daemon and one-shot commands on that host. This does not fence a second machine. Require the old coordinator to be stopped before failover. A replacement must be able to list and restore without taking ownership of scheduling.

### Package boundaries

| Go package | Owns |
| --- | --- |
| `safe.go` | Thin embedded facade with `Open`, `App`, option types and typed results |
| `cmd/safe` | Flags, process signals, exit status and dependency wiring |
| `config` | Strict YAML, relative includes, typed sources, store references and offline validation with locations |
| `internal/engine` | Scheduling, run IDs, concurrency, cancellation, retry policy and success criteria |
| `internal/server` | Shared filesystem selection, local and SSH execution, file metadata and tree restore |
| `internal/bucket` | Paginated S3 reads, conditional fetches, object metadata and S3 restore |
| `internal/repository` | Snapshot publication, history lookup, verification and retention planning |

Keep the Go boundary small. The runner requests one snapshot from one source. The producer returns a sealed staging directory only after capture and cleanup succeed. The repository adapter owns the commit decision. The scheduler never interprets SSH output or constructs object keys. A future input needs a reader, a matching restore path and validation for its YAML key.

## Scheduling and failure boundaries

1. Compile the entire plan offline. Before a write, resolve the selected profiles, verify destination independence, check mounts and host keys, and confirm the expected repository identity. A missing repository requires explicit initialization. Never silently replace one after an access error.
2. Persist the first interval anchor and last handled scheduled time in a small local journal, updated by atomic replacement and directory sync. Evaluate cron in the [runtime timezone](operations.md#runtime), UTC by default. A manual run leaves the interval anchor unchanged. Coalesce missed ticks into one. Queue in due-time order and apply the [resource budget](operations.md#limits), defaulting to one concurrent run. Distinct sources progress independently after a failure.
3. Use a stable ID for a scheduled occurrence derived from history, schedule revision and due time. Persist the ID before starting. Retry transient errors with bounded backoff and jitter. Reconcile an ambiguous write by looking up that ID before retrying. Refuse automatic retry if the repository cannot establish whether it committed.
4. On shutdown, cancel outstanding reads and uploads and wait for child processes. Publish only successful input. Keep incomplete data out of recovery listings. After a crash following publication, reconcile from the store before advancing the journal. If the journal is lost, rebuild history from the store and start a new interval anchor explicitly.
5. Record source, run ID, scheduled time, completion time, bytes read, bytes stored, snapshot ID and result in structured logs. Redact credentials and object names by default. Monitor the last successful snapshot per source outside the coordinator so a dead scheduler also raises an alert.

At one worker, size the schedule against total read time, retries and verification. Four simultaneous 02:00 entries start in sequence. Budget worst-case daily input as the sum of selected bytes times runs per day for each source. Measure this separately from newly uploaded bytes. If runs fall behind, stagger cron entries, then consider bounded parallel reads across hosts.

## Input contracts

**Server.** Select `local: true` explicitly or use the configured SSH destination. Both modes produce the same relative tree. Check mount identity, compute included local mounts once, prune virtual and overlay views, and report exclusions before starting. Keep Safe's staging area, journal, cache, temporary files and credentials outside the selected tree or explicitly exclude their exact paths. Protect recovery material separately. A local process must never reread its own output.

For SSH, use the system OpenSSH client with host verification, batch mode and agent forwarding off. Keep credentials on the coordinator. Use rsync protected arguments and literal filter rules. For hooks, transport argument vectors through a fixed launcher or a tested POSIX argument encoder. Never concatenate raw YAML into command strings. Propagate the remote exit status even after the last payload byte. Avoid a permanent root key that can execute arbitrary commands on the entire fleet. Use dedicated accounts or restricted capture commands with enough read privileges for the chosen tree.

**S3.** List the configured prefix to exhaustion, preserving each key exactly. With versioning, read the observed current version by ID. Otherwise use a conditional GET against the observed ETag. Treat the ETag as a precondition, never as the integrity digest. A missing or changed object triggers a bounded retry of the scan. Record bytes, length, content headers, user metadata and a content digest. Never map an arbitrary object key to a filesystem path. Test keys such as `a`, `a/b`, `a/../b`, and a zero-byte key ending in `/`. Check each provider's [conditional request support](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-requests.html) before relying on it.

**Consistency.** File capture spans time. A live database needs an externally prepared stable snapshot or a coordinated maintenance window. Use [server hooks](configuration.md#capture-hooks) to prepare the tree. Validate the resulting mount before copying it. Safe never silently stops services. A completed S3 scan captures the observed objects over a time interval. Files and buckets have independent completion times. For a coupled restore, quiesce writers across both sources and record both snapshot IDs.

## Capture and incremental transfer

Safe uses a private, persistent working tree per source. The previous successful offsite snapshot is the recovery point. A local working tree can be discarded after a crash and rebuilt from the source. Retain the separate cleanup journal until its obligations have been discharged.

```text
preflight -> record cleanup -> before -> copy -> after -> guard -> restic -> verify -> receipt
                                   |       |
                                   +-------+--> attempt cleanup on failure, no upload
```

**Server files.** Use [rsync](https://download.samba.org/pub/rsync/rsync.1) for local and remote capture. Both endpoints need a compatible version. Checksum comparison can read the whole tree while transferring changed content. Preserve numeric IDs, ACLs, xattrs, hard links and sparse layout. Use rsync’s receiver-side fake-super mode on a compatible Linux staging filesystem to represent privileged attributes in xattrs. Round-trip that metadata via rsync on recovery. Reject unsupported combinations until proven with fixtures. Treat a changed or missing file that rsync reports as an incomplete transfer as a failed capture. Reconcile deletions only inside the owned staging tree. Require a verified mount and successful traversal before accepting a newly empty selection. Never remove a file on the source.

**Buckets.** Use the AWS SDK for Go v2 with an explicit profile per endpoint. Keep a versioned catalog within the staged snapshot mapping opaque object IDs to original keys, metadata, digests and version IDs. Reuse a verified local payload only for an identical pinned version in the same bucket. Without a reliable version identity, re-read conditionally and capture fresh metadata. S3 scans can therefore still cost a full download. Replace the catalog atomically and publish only the referenced payload set. Recover objects through the SDK, including empty objects and headers. Verify restored content against the catalog.

**Cost.** Persistent staging needs space for the sum of selected live datasets, temporary changes to the largest in-flight files, cache and filesystem headroom. It contains plaintext. Use an encrypted volume accessible only to the coordinator, isolated per source and mounted with execution, setuid and devices disabled. Size by selected bytes and inodes before rollout. For example, four selected 20 GiB trees need about 80 GiB before buckets and overhead. Deduplication at the destination does not shrink this requirement. If capacity is insufficient, stop before running hooks. Evaluate a disposable per-run stage or a different backend after measuring actual hosts.

## Repository and publication

Use restic format v2 through a version-pinned CLI adapter. This keeps encryption, compression, chunking, deduplication and object packing in a maintained implementation. Every completed snapshot describes a full selection. [Shared repositories](https://restic.readthedocs.io/en/stable/040_backup.html) can reuse chunks across sources. Pass passwords through mounted files and isolate subprocess credentials.

Under the configured S3 prefix, reserve `repos/shared/` for store-wide deduplication or `repos/by-source/<name>/` for per-source repositories. Bind an initialized store to its layout and repository IDs. Scope, repository ID and original source name travel with recovery records. Give each source a stable logical identity independent of container hostname and keep its file root stable across backups.

1. Lock the source and staging tree. Verify the sealed input. Record the source and occurrence ID as internal restic metadata at creation. Derive [hash tags and latest](configuration.md#snapshot-selectors) from successful receipts. Never mutate a snapshot to move a reference. Keep machine-readable output separate from logs.
2. Keep [anomalous candidates](operations.md#guard) on hold outside the normal publication path. Require zero exit status, an exact snapshot ID and a successful lookup of that snapshot and expected roots. [Restic can create a partial snapshot on exit code 3](https://restic.readthedocs.io/en/stable/040_backup.html). Exclude it from success, retention and automatic restore.
3. Write a small completion receipt outside the repository under `commits/<opaque-history-id>/<run-id>.json`. Include schema version, repository ID, snapshot ID, capture interval and completion time. Keep filenames, bucket contents and secrets out of receipts. Use conditional creation and verify ambiguous acknowledgments by reading back the exact receipt. Require provider support before activation. Only matching receipts with valid snapshots count as published.
4. Rebuild the tag window from valid receipts. Reserve unique short prefixes durably before exposing them. On a short-prefix collision, extend the new tag. Store the full ID for restore and share. A crash before publication can leave an orphan snapshot. Quarantine it for verification. Never infer success from a tag alone. If the receipt exists, validate and reconcile locally without running hooks again. An upload retry uses the same sealed stage. A capture retry is a new attempt after cleanup.
5. Run separate [repository checks with data reads](https://restic.readthedocs.io/en/stable/045_working_with_repos.html) and periodic test restores. Reading the snapshot record alone cannot detect every missing or corrupt data pack.

## Retention and compromise

Protect the newest `tags` snapshots when configured, then calculate the [union of retention rules](configuration.md#retention) independently for each source using successful receipts. Preview exact snapshot IDs. Recompute under an exclusive maintenance lock before applying a plan. Reconcile pending retirements before deleting any data packs. Run restic maintenance at repository scope so a kept snapshot in another source can still use shared data. Never prune unknown histories or unverified orphan snapshots automatically.

Keep the S3 destination in a separate administrative account. Separate capture credentials, maintenance credentials and an offline recovery copy of repository passwords. Allow the writer to manage temporary restic locks only as required. Test the provider's actual permissions for data, locks and receipts. Denying deletion alone does not prevent overwrites.

For an immutable copy, replicate a consistent, verified repository generation and its receipts into an independently controlled, versioned archive. Record the exact object versions needed for recovery. [Object Lock protects individual versions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-lock.html). Do not apply a blanket retention lock or a deep archive lifecycle to the live working repository. Lock files must be removable, maintenance rewrites packs, and retained snapshots can reference very old objects. Safe v1 does not automate this second copy. Test it before claiming protection from coordinator compromise.

## Recovery drill and implementation order

1. Compile and validate example configurations. Disallow mixed local and SSH access, overlapping buckets and destinations, and untrusted hooks.
2. Prove the repository adapter with a small Linux tree. Back it up twice, modify one file, measure uploaded bytes and restore both versions. Reject incomplete input and disk exhaustion.
3. Exercise SSH and hook failures. Kill the coordinator between preparation and cleanup and test the independent restart timer. Verify metadata after a clean-machine restore, including ownership, ACLs, hard links, symlinks and xattrs.
4. Capture a versioned and an unversioned test bucket. Simulate overwrite, deletion and a failed multipart upload. Recover the older state into an empty test bucket and compare the exact keys and bytes.
5. Lose the worker, local journal, cache and working trees. Rebuild using the offline store descriptor, credentials, password and pinned tools. Verify a known recovery ID. Restore into a new isolated system, validate services and record elapsed time. Never start a recovered system with production network access by default.
6. Exercise a shared repository where one source expires a snapshot while another still references its chunks. Permit destructive maintenance only after this test and a recovery drill pass. Run equivalent CLI and embedded Go tests. Release the image and module together.

## Alternatives considered

| Choice | Benefit | Cost or limit |
| --- | --- | --- |
| **Private stage and restic CLI** | Shorter hook window, incremental transfer, mature storage engine | Working disk proportional to selected data and runtime executables |
| Stream an archive through restic | Small local disk requirement | Reads the full source each run, extends downtime under backpressure and makes selective recovery harder |
| In-process repository library | Can avoid child processes | Couples the Go API to backend internals and needs a separate interoperability and metadata proof |
| Independent full archives | Simple recovery in isolation | Repeated storage of unchanged data and larger upload windows |
