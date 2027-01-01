# How Safe runs a backup

**ADR 001 · Accepted · 2026-12-30.** This is the target contract for the Go service. Commands below describe the intended CLI. The [configuration reference](configuration.md) defines the YAML.

## The recovery requirement

An operator with a clean Linux machine, a store address, recovery credentials and a snapshot ID must be able to recover a tree or a bucket after losing the scheduler, its configuration and every source server. Test this before relying on a single scheduled run.

Start with one operator, four Linux servers, several S3 buckets and one independent S3 destination. Each source has one schedule and one recovery history. A file tree requires an installed OS or a mounted replacement filesystem for recovery. It omits the partition table and boot sectors.

## Docker and embedded Go

The primary distribution is a versioned multi-architecture image at `ghcr.io/xlsft/safe` for Linux amd64 and arm64. Publish the Go module `github.com/xlsft/safe` from the same release tag. The current development image uses the `edge` tag. See the [runbook](runbook.md) for implemented behavior and limitations.

The image bundles Safe, the OpenSSH client, time zone data and CA certificates. One Go engine reads sources, persists encrypted objects and restores them directly. Ship a read-only root filesystem, a private writable state volume, read-only configuration and separate secret mounts. Validate tool capabilities at startup. Pin deployed images by digest. Expose no listener by default. An optional private [metrics endpoint](operations.md#metrics) is separate from the gateway. Never require the Docker socket or privileged mode by default.

An optional [download gateway](sharing.md) uses a separate process from the same image. Only the gateway receives public traffic.

The host running Docker can itself be an SSH source. This is the simplest approach for host-side hooks. For direct access, bind the intended tree under `/host`, set `root: /host`, validate [recursive read-only mounts](https://docs.docker.com/engine/storage/bind-mounts/) and fail closed on missing mounts or unreadable files. A process inside a container cannot assume its root is the host. Exclude the state volume's backing path, mounted secrets, active sockets and caches from self-backup. If their locations cannot be established, refuse capture until the operator supplies safe paths. A read-only mount can still disclose all readable host credentials.

### Embedded API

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

`app.Reload(ctx, cfg)` replaces the plan using the same checks as SIGHUP. `Open` validates options and injects dependencies. It never starts timers, runs hooks or creates a repository. A host application can call `app.Run(ctx, "web")` directly without starting `Serve`. CLI commands and Go methods return the same typed run IDs, snapshot IDs and errors. An embedded application needs OpenSSH only for SSH sources and user executables only for configured hooks. It can provide credential resolvers and an event sink without setting process-global environment variables. Require an explicit opt-in (`--allow-hooks` or `Options.AllowHooks`) for trusted configurations. Reject configured hooks when disabled.

| CLI | Go entry point | Effect |
| --- | --- | --- |
| `safe validate` | `config.Load` | Compile offline |
| `safe plan web` | `app.Plan` | Inspect access and mount selection without hooks or writes |
| `safe init archive` | `app.Init` | Create expected repositories explicitly |
| `safe serve` | `app.Serve` | Run schedules until canceled |
| `safe run web` | `app.Run` | Run a named source once |
| `safe snapshots archive` | `app.Snapshots` | List committed histories, including retired sources |
| `safe verify archive --full` | `app.Verify` | Check repository integrity |
| `safe restore archive ID --into /recovery` | `app.Restore` | Restore into an empty tree or explicit S3 destination |
| `safe prune archive` | `app.Prune` | Preview retention. Require an explicit apply option and maintenance credentials for deletion |

For S3 sources, `safe plan` resolves the source profile and requests a listing of at most one key under the configured prefix. This tests list access even for empty prefixes. Individual object permissions are checked during capture. Safe opens the destination repository for local routes. A parent route reports the configured target without contacting the receiver.

On reload, Safe opens newly added repositories and rechecks stores with changed repository identity or S3 credential references. A failed check leaves the previous plan active. Recovery export checks every store when enabled.

Recovery commands accept a store-only recovery descriptor and need no source login. Normal scheduling requires both stores and sources.

## Optional private network

[Safe Network](network.md) connects existing instances. A receiver runs the repository writer and registry. Each sender runs its local plan and initiates the connection. The standalone path below remains the default.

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
                   +------- bounded streams -----+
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
| `event` | Typed, versioned operational events shared with embedded clients |
| `integration/telegram`, `integration/webhook`, `integration/heartbeat` | Independent optional [adapters](integrations.md) with separate dependencies and retry state |
| `internal/engine` | Coordinate runs, cancellation, retry policy and success criteria |
| `internal/schedule` | Cron calculation, interval anchors and missed occurrences |
| `internal/state` | Local journals, file locks and scratch budgets |
| `internal/secret` | Secret resolution, keychain and age envelopes |
| `internal/share` | Download grants, private sockets and HTTP redemption |
| `internal/sources/server` | Shared filesystem selection, local and SSH execution, file metadata and tree restore |
| `internal/sources/bucket` | Conditional object capture and metadata |
| `internal/targets/s3` | Repository object writes, deletion and multipart restore |
| `internal/transport/s3client` | Credentials, prefix handling and pagination for both roles |
| `internal/repository` | Snapshot publication, history lookup, verification and retention planning |

Keep the Go boundary small. The runner requests one snapshot from one source. Each producer streams entries, metadata and bytes. An explicit final capture result and successful cleanup are required before publication. The repository adapter owns the commit decision. The scheduler never interprets SSH output or constructs object keys. A future input needs a reader, a matching restore path and validation for its YAML key.

## Scheduling and failure boundaries

1. Compile the entire plan offline. Before a write, resolve the selected profiles, verify destination independence, check mounts and host keys, and confirm the expected repository identity. A missing repository requires explicit initialization. Never silently replace one after an access error.
2. Persist the first interval anchor and last handled scheduled time in a small local journal, updated by atomic replacement and directory sync. Evaluate cron in the [runtime timezone](operations.md#runtime), UTC by default. A manual run leaves the interval anchor unchanged. Coalesce missed ticks into one. Queue in due-time order and apply the [resource budget](operations.md#limits), defaulting to one concurrent run. Distinct sources progress independently after a failure.
3. Use a stable ID for a scheduled occurrence derived from history, schedule revision and due time. Persist the ID before starting. Retry transient errors with bounded backoff and jitter. Reconcile an ambiguous write by looking up that ID before retrying. Refuse automatic retry if the repository cannot establish whether it committed.
4. On shutdown, cancel outstanding reads and uploads and wait for child processes. Publish only successful input. Keep incomplete data out of recovery listings. After a crash following publication, reconcile from the store before advancing the journal. If the journal is lost, rebuild history from the store and start a new interval anchor explicitly.
5. Record source, run ID, scheduled time, completion time, bytes read, bytes stored, snapshot ID and result in structured logs. Redact credentials and object names by default. Monitor the last successful snapshot per source outside the coordinator so a dead scheduler also raises an alert.

At one worker, size the schedule against total read time, retries and verification. Four simultaneous 02:00 entries start in sequence. Budget worst-case daily input as the sum of selected bytes times runs per day for each source. Measure this separately from newly uploaded bytes. If runs fall behind, stagger cron entries, then consider bounded parallel reads across hosts.

## Input contracts

**Server.** Select `local: true` explicitly or use the configured SSH destination. Both modes produce the same relative tree. Check mount identity, compute included local mounts once, prune virtual and overlay views, and report exclusions before starting. Keep Safe's journal, cache, temporary files and credentials outside the selected tree or explicitly exclude their exact paths. Protect recovery material separately. A local process must never reread its own output.

For SSH, use the system OpenSSH client with host verification, batch mode and agent forwarding off. Keep credentials on the coordinator. Invoke the same versioned Safe binary in one-shot `safe read` mode on the Linux source. The operator installs it once. It needs no daemon, repository access or S3 credentials. Send a bounded, versioned read request over stdin and receive framed entries. Reuse the local walker. Validate protocol version, selected paths and a final success frame. Reject unknown frame types, length overflows or path escapes. For hooks, transport argument vectors through a fixed launcher or a tested POSIX argument encoder. Never concatenate raw YAML into command strings. Propagate the remote exit status even after the last payload byte. Avoid a permanent root key that can execute arbitrary commands on the entire fleet. Use dedicated accounts or restricted capture commands with enough read privileges for the chosen tree.

**S3.** List the configured prefix to exhaustion, preserving each key exactly. With versioning, read the observed current version by ID. Otherwise use a conditional GET against the observed ETag. Treat the ETag as a precondition, never as the integrity digest. A missing or changed object triggers a bounded retry of the scan. Record bytes, length, content headers, user metadata and a content digest. Never map an arbitrary object key to a filesystem path. Test keys such as `a`, `a/b`, `a/../b`, and a zero-byte key ending in `/`. Check each provider's [conditional request support](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-requests.html) before relying on it.

**Consistency.** File capture spans time. A live database needs an externally prepared stable snapshot or a coordinated maintenance window. Use [server hooks](configuration.md#capture-hooks) to prepare the tree. Validate the resulting mount before copying it. Safe never silently stops services. A completed S3 scan captures the observed objects over a time interval. Files and buckets have independent completion times. For a coupled restore, quiesce writers across both sources and record both snapshot IDs.

## Safe v1 in S3

The Go engine owns the format. Use the AWS SDK for Go v2, bounded I/O and maintained encryption libraries. The layout below is relative to a dedicated store prefix. An explicit init creates a unique repository ID. Share the scope for `deduplication: store`, or isolate one scope per source for `source`. Seal each keyset to the worker and, when configured, the offline [recovery recipient](recovery.md#loss-of-the-coordinator). The store descriptor binds these choices. Refuse unrecognized versions and identity or scope mismatches.

```text
v1/store.json                         public format and repository ID
v1/keys/<generation>.age              encrypted repository keyset
v1/recovery/<generation>.age          optional offline recovery bundle
v1/deleting/<digest>/<request>        pending block deletion
v1/<scope>/blocks/<shard>/<id>        encrypted content
v1/<scope>/manifests/<id>             encrypted pages and root
v1/<scope>/commits/<history>/<run>    immutable completion receipt
v1/<scope>/holds/<history>/<run>      quarantined manifest reference
v1/<scope>/retired/<history>/<run>    explicit retirement record
```

### Data path

1. Preflight the repository, source and limits. Journal pending cleanup before the optional preparation hook. Enumerate the selected tree or object set, recording metadata in a deterministic order. Use byte-preserving encodings for Linux paths and S3 keys. Enforce safe paths on restore. Keep hard links, timestamps, numeric IDs, modes, ACLs and xattrs. Restore sparse files by skipping aligned 4 KiB blocks of zeros. Snapshots do not record the original extent map. Allocation depends on the destination filesystem, so plan for the full logical size. Never materialize S3 keys as local paths.
2. Split each file or object using `stores.<name>.repository.block` (8 MiB by default). Freeze it at job admission. Record lengths in the manifest. A change affects new snapshots only and can reduce deduplication. Restore and verify use recorded lengths, even when the current configuration is smaller. Cap decoded blocks at 64 MiB. Record zero-length entries without blocks. Use separate per-scope content IDs computed with standard HMAC-SHA-256 over original bytes. A repeated block reuses one object. An insert can shift the following blocks. The first version favors simplicity over optimal reuse. Small files can cost one S3 request each. Measure both request count and changed bytes.
3. Compress new blocks with Go gzip, using the default level only when smaller for `auto`, best compression for `max` and raw bytes for `off`. Use a maintained [Tink AEAD](https://developers.google.com/tink/aead) implementation for blocks, metadata, receipts and holds. Bind repository ID, format, scope, object kind and immutable object key as associated data. Keep independent encryption and content-ID keys in the encrypted keyset. Limit decompression to declared lengths and fixed format bounds. Recompute IDs when reading.
4. Create objects with [conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html). Require compatible semantics before activation. Reconcile conflicts and ambiguous responses against the exact expected ID. On reuse verify presence and stored integrity information, reading and authenticating when evidence is missing. A cache hit alone proves nothing.
5. Stream encrypted manifest pages of bounded size with ordered block references and lengths. The root identifies a complete snapshot by source, format, capture interval, run ID, selection and ordered page IDs. Use SHA-256 of the exact serialized root bytes before encryption as the full snapshot ID. Each snapshot resolves without replaying a parent chain. Worker and page limits bound the payload buffers. For trees with hard links, budget additional memory for the [per-target index](operations.md#guard).
6. After the producer exits, attempt mandatory cleanup. Run [guards](operations.md#guard) against the previous approved manifest. A failed read or failed cleanup never publishes. A complete anomaly gets a protected hold. Otherwise verify the root, pages and payloads of all referenced blocks, then create the unique completion receipt last. Only a valid receipt can advance [hash tags and latest](configuration.md#snapshot-selectors). Reconcile lost acknowledgements by run ID.
7. Restore into a clean destination. Check the repository identity, receipt, manifest ID, page references and each decoded block before accepting content. Restore metadata after writing files. Verify the requested keys and bytes in the destination bucket. Stop on corruption without overwriting an existing installation.

### Costs and failure boundaries

Incremental storage saves destination traffic. A local or SSH capture can still read the entire selection. With SSH this can transfer the whole tree to the coordinator. Reuse a prior S3 block list only for the same pinned, immutable source version and verified destination references. Otherwise perform conditional reads. A failed transfer retries the buffered block within the run deadline. A lost process starts a fresh capture after reconciling cleanup and receipts. Existing blocks remain reusable.

The steady-state path requires a small journal, bounded block buffers and metadata space. It keeps no full local mirror. The [disk budget](operations.md#disk-budget) covers temporary metadata. [Downloads](sharing.md) stream deterministic archives from a pinned snapshot without creating a local archive. Streaming ties hook duration to network throughput. For databases prefer an externally mounted consistent snapshot. Direct service stops require an independent on-host restart timer.

### Maintenance and operator control

Plan [retention](configuration.md#retention) from valid receipts per source. Require an explicit maintenance role and confirmation to apply. Exclude concurrent writes, reads and verification during collection. Record retirement before reclaiming data. Mark every block and page still reachable from a retained snapshot, unresolved hold, pinned export or active upload in **all** source histories within the scope. Follow the [verification policy](operations.md#verification). Keep unknown or corrupt histories and abort cleanup on incomplete enumeration. Delete only unreferenced objects after a grace interval and a second check. Retain short-ID reservations to prevent accidental reuse.

Use separate credentials for reads, writes and destructive maintenance. Object Lock is an operator choice. Safe does not require, configure or certify it. Report denied deletions as deferred and never bypass retention. Without independently protected storage a compromised administrator can delete the archive. Authenticated data alone cannot detect a complete rollback to a previously valid generation. Keep a trusted checkpoint outside the worker for high-assurance recovery.

## Recovery drill and implementation order

See [keys and disaster recovery](recovery.md) for credential boundaries.

1. Compile and validate example configurations. Disallow mixed local and SSH access, overlapping buckets and destinations, and untrusted hooks.
2. Prove the repository adapter with a small Linux tree. Back it up twice, modify one file, measure uploaded bytes and restore both versions. Reject incomplete input and disk exhaustion.
3. Exercise SSH and hook failures. Kill the coordinator between preparation and cleanup and test the independent restart timer. Verify metadata after a clean-machine restore, including ownership, ACLs, hard links, symlinks and xattrs.
4. Capture a versioned and an unversioned test bucket. Simulate overwrite, deletion and a failed multipart upload. Recover the older state into an empty test bucket and compare the exact keys and bytes.
5. Lose the worker, local journal, cache and keychain. Rebuild using the offline store descriptor, independent S3 credentials, offline identity and compatible Safe image. Verify a known recovery ID. Restore into a new isolated system, validate services and record elapsed time. Never start a recovered system with production network access by default.
6. Exercise a shared repository where one source expires a snapshot while another still references its chunks. Permit destructive maintenance only after this test and a recovery drill pass. Run equivalent CLI and embedded Go tests. Release the image and module together.
