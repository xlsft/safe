# Safe Network

Connect running Safe instances and manage them from a laptop. Use one existing instance as the registry. It can also accept snapshots and write them to S3. Nothing has to run on the laptop between commands.

```text
laptop  ── management ──► vault ── encrypted snapshots ──► S3
gitlab  ── file stream ──►   ▲
web     ── file stream ──────┘
```

Each machine owns its YAML, identity, hooks and schedules. Joining a network changes membership only. A local store still works independently. You can omit the entire network configuration for [standalone use](../README.md#quick-start).

**Upgrading to v0.4.3.** Settle pending commands and held runs on their original routes before switching networks, removing a receiver or changing sender identities. Older local journals lack these bindings. Upgrade receivers first so they can report when a delayed approval was originally held. A delayed approval covers the original capture. A later missed backup remains due.

## Start two instances

Use the same build on all machines. Pick a reachable private address for the listener. Keep the operator socket, state directory and secrets private. In Docker, mount a persistent state volume per instance. Bind the listener inside the container and publish its port only on the private host interface. Use TCP passthrough if you need a proxy. Safe authenticates the TLS peers itself.

**On vault**, adapt [vault.yaml](../examples/network/vault.yaml) and save it as `safe.yaml`. Set up the AWS profile and [keychain entries](recovery.md#keychain) named `archive_writer` and `archive_identity`. Choose a dedicated bucket or prefix. For a **new** repository, configure recovery first and run `safe init archive` once.

```yaml
node: {name: vault, listen: "10.0.0.5:7443"}
stores:
  archive:
    s3: {profile: offsite, bucket: example-backups, credentials: {key: archive_writer}}
    repository: {identity: {key: archive_identity}, block: 4MiB}
receive:
  archive:
    to: archive
    allow: [gitlab/system]
    concurrency: 2
```

**On gitlab**, save [gitlab.yaml](../examples/network/gitlab.yaml) as `safe.yaml`. Set the root to the directory you want to capture. In Docker, this must be a path visible inside the container. For a live database, prepare a consistent snapshot or dump with [hooks](configuration.md#capture-hooks).

```yaml
node: {name: gitlab, network: xlsft, parent: vault}
sources:
  system:
    server: {local: true, root: /srv/gitlab}
    schedule: {cron: "0 2 * * *"}
    to: {parent: archive}
    tags: 30
```

Start each instance with `safe serve`. Run local operator commands as the service user with the same state directory. Use `-c PATH` for alternate YAML paths. Network settings and receiver permissions require a restart after editing.

## Create a network and join it

1. On **vault**, run `safe network identity` and record the public `Device` fingerprint. Run `safe network create xlsft` once. It initializes the registry and prints a one-use administrator invitation. Use `safe network admin` on the same host for a replacement invitation.
2. On **your laptop**, run `safe login https://10.0.0.5:7443 --pin VAULT_ID`. Substitute the fingerprint obtained through an independent channel. Paste the invitation at the hidden prompt. A client requires no backup YAML.
3. On **gitlab**, run `safe network identity`. Give the public device ID to the administrator.
4. On **your laptop**, run `safe network invite gitlab --id GITLAB_ID --access 365d`. Send the resulting invitation privately to the operator of gitlab.
5. On **gitlab**, run `safe network join https://10.0.0.5:7443 --pin VAULT_ID`. Paste the invitation. The running instance proves possession of the registered device key. Only that device can redeem this invitation.

Invitations can also be piped on stdin. Do not put them in command arguments, logs or issue reports. The HTTPS address is optional if the listener address in the ticket is reachable. The ticket contains the server certificate. Use `--pin` to compare its public key with a separately obtained fingerprint before connecting.

A member with just `node: {name: web, network: xlsft}` can join without sending any files. Add `parent: vault` under `node` and `to: {parent: archive}` to a source to enable forwarding. A plain `to: archive` always selects a local store. Both source plans and receiver allowlists must agree.

## Run from your laptop

```sh
safe network ls
safe network use xlsft
safe nodes
safe run gitlab/system
safe status gitlab/system
safe snapshots gitlab/system
safe download gitlab/system@latest --all --into snapshot.tar
```

`safe run` returns a queued operation ID. An online sender polls every five seconds. An undelivered request expires after 15 minutes. Each delivery starts a separate execution window of the receiver timeout plus 15 minutes for admission and reporting. Repeated requests for a pending source return the same ID while the issuer retains permission to run it. If that permission expires before delivery, status shows `expired` and another operator can queue a new request. Wait for `LastCommand` and `Result` in `safe status` before downloading. `Pending` identifies an outstanding request. `LastSeen` is the last poll, which can be delayed by long jobs. A local operator can also run `safe run system` on gitlab.

Use `--network NAME` to select a profile for one command. Profiles and device keys live in an encrypted client keychain under `SAFE_HOME` (default `safe` under the OS user config directory). Set `SAFE_CLIENT_IDENTITY` before the first login to keep the unlock key on a separate protected mount. The default is `private/client.agekey` under the same directory. Protect both files. A login replaces the local profile with the same network name. Revoke unused devices on the registry too.

Local backups exclude the network keychain (`client.age`) and its unlock key for the account running Safe, including hard links. The worker uses its own environment to locate them. If you set `SAFE_HOME` or `SAFE_CLIENT_IDENTITY` at login, use the same paths for the worker. Explicitly exclude keys belonging to other users, old key locations and credentials on SSH sources.

## Give someone access

```sh
safe user invite alex --on gitlab/system --allow status,snapshots,run --ttl 15m --access 30d
safe members
safe network revoke DEVICE_ID
```

Alex runs `safe login` with the invitation on their own computer. The invitation expires in 15 minutes. Access lasts 30 days from activation. Node and user invitations default to these durations. Administrator invitations grant one year. Check `Until` in `safe members` and plan renewals before expiration. Use a new invitation to rejoin an expired device. Revocation takes effect on the registry and cancels active requests and download links issued by the revoked device. Files already downloaded remain with their recipients.

| Permission | Scope and operation |
| --- | --- |
| `status` | Last contact and snapshot status for one source |
| `snapshots` | Snapshot and hold metadata for that source |
| `run` | Queue its existing local plan, including any enabled hooks |
| `read` | Download a tar archive. Select `--all` or `--path /subtree` |
| `share` | Requires `read` and the receiver's [gateway policy](sharing.md). Add `gitlab/system` to `share.sources` |
| `restore` | Requires `read` and a dedicated absolute `receive.archive.restore` directory. Server files go into a fresh subdirectory on vault |
| `review` | Approve or reject held snapshots with `safe approve gitlab/system ID` or `safe reject gitlab/system ID` |
| `prune` | Use `--on archive` for the receiver. This covers its **entire backing store**, including any other sources. Apply requires separate `receive.archive.maintenance` credentials and a healthy verification cycle |
| `members` | Delegate a subset of permissions within the same scope and access lifetime |

Use `safe share gitlab/system@latest --all --ttl 15m` to issue a link, `safe shares --remote` to list your grants and `safe revoke ID --remote` to revoke one. Administrators can manage all grants. Link expiration is bounded by both the share policy and the issuing device's access. Keep the public download gateway separate from the private network listener.

Use `safe prune --remote archive` for a preview. Never grant store maintenance to a source-only operator. Restoring S3 objects to a bucket remains a local operator action on the receiver.

## Data and failure boundaries

- The registry accepts HTTPS with TLS 1.3. Each device proves possession of its own key. Authorization checks the registered public key, role, scope and expiration on each request. The listener accepts uploads only over HTTP/2. Only the local Unix socket can create a registry or bootstrap administrators.
- The receiver admits work before the sender runs hooks. A source sends its selected bytes over TLS. Vault sees plaintext and performs block encryption, deduplication and publication. Only vault needs archive credentials. All selected bytes can cross the private network on each run.
- `receive.archive.concurrency` limits concurrent streams for that receiver. The global `limits.concurrency` also applies and defaults to one. Stagger schedules and size the receiver for aggregate traffic. A single registry and receiver serve this topology. There is no automatic failover or distributed lock.
- The receiver stores the qualified source as `gitlab.system`. It pins the device ID, receiver, store, guard and retention at first admission in `state/received/gitlab.system.json`. Changes require operator review on vault. Preserve the previous binding and check the source history before changing a policy or replacing a device. Never point another writer at the same repository.
- If the parent cannot be reached before capture, the scheduler keeps the same occurrence and retries after 30 seconds. Once capture begins, a failed transfer cannot publish a partial snapshot. The next capture reads the source again. The receiver records completed and held commands before sending its final response. The sender journals a command before starting hooks. If the response is lost, it checks the original run against receiver receipts, including after a restart. A missing receipt means the command failed. If the acknowledgement is lost, the sender resends only the recorded result. To capture current files after a failure, queue a new command. A missed historical state cannot be reconstructed from current files.
- A successful `safe download` may print JSON with counts of omitted entries, including hard links outside a selected subtree. Check the output before using a partial export. Older receivers do not send these counts. Local downloads require a filesystem with hard link support to publish the finished archive without replacing an existing file.
- Upgrade both network peers to coalesce temporary S3 read failures into a single outcome. Older peers can report a failed upload before a successful retry.
- Upgrade the receiver first. Keep the original route available until pending runs have been reconciled. Older scheduling journals lack destination information, so upgrade and reconcile before changing a route. New journals remember the original destination. If it goes offline, Safe keeps the run pending. For an older remote command without saved routing information, restore its original source configuration to resolve it.
- Keep each node's state private and persistent. The service uses a private machine key under `state/network`. Keep the [offline recovery material](recovery.md) separately. Run `safe recovery-export` on vault after changes and save the trusted digest offsite. A recovered `network-review.json` is an inventory for review. It excludes live keys, tickets and queued jobs. Restore the archive using independent credentials, fence the old writer and re-enroll trusted members before restarting. Back up sender plans separately.
- Embedded applications can call `safe.Serve(ctx, app)` after `safe.Open` to run all configured listeners. `app.Serve(ctx)` remains the scheduler-only API.
