# Run Safe

Safe is pre-release software. Start with a disposable bucket prefix and isolated source. Keep an independent backup until you have rehearsed a clean-host restore. This guide covers the current commands. The architecture pages describe the target behavior and remaining constraints.

## Build and validate

Use Go 1.26.3 or a compatible newer toolchain. The same binary runs the scheduler, CLI, SSH reader and public gateway.

```sh
go build -o ./safe ./cmd/safe
./safe validate -c examples/fleet/safe.yaml
./safe help
```

For Docker, use the latest tested commit tag from [Actions](https://github.com/xlsft/safe/actions/workflows/build.yaml) or build the local host image.

```sh
sh scripts/build.sh
docker build -f Dockerfile -t safe:local dist
export SAFE_IMAGE=safe:local
docker compose config
```

The [Compose file](../compose.yaml) maps `local/config`, `local/aws`, `local/ssh` and `local/secrets` read-only. Put the YAML in `local/config/safe.yaml`. Make secrets readable only by the service user (UID 65532 in the image). Mount persistent state and cache outside the source selection. For a repository containing privileged files, install the matching Linux `safe` binary in the SSH user's PATH and configure trusted host keys. Test the account's read access first. SSH uses a one-shot `safe read` invocation. A local source in the container sees only its own mounts.

## First snapshot

Provision a dedicated S3 prefix with list, read and conditional create access. Set the region and endpoint in an AWS profile. For S3-compatible storage use the profile's `endpoint_url`. Keep credentials in the corresponding credentials file or the encrypted keychain. Never point a backup destination at an overlapping source.

This example runs directly on a host. Replace the bucket, prefix, profile and absolute paths. Mount a small test tree under the configured source root. Use an empty, private working directory outside that tree.

```yaml
runtime:
  state: /var/lib/safe
  cache: /var/cache/safe
limits:
  concurrency: 1
  disk: {max: 64MiB, reserve: 512MiB}
stores:
  archive:
    s3: {profile: offsite, bucket: example-backups, prefix: safe-lab/}
    repository:
      block: 4MiB
      identity: {file: /run/secrets/archive.agekey}
recovery:
  to: archive
  recipient: /etc/safe/recovery.pub
sources:
  demo:
    server: {local: true, root: /srv/demo}
    schedule: {every: 6h}
    to: archive
    tags: 10
```

On a separate recovery machine, generate a key with `safe keygen --out recovery.agekey`. Save only its printed public recipient in the worker's `/etc/safe/recovery.pub`. Preserve the private file offline. Generate a different working identity on the worker. Never regenerate keys to resolve an access error.

```sh
safe keygen --out /run/secrets/archive.agekey
safe validate
safe init archive
safe plan demo
safe run demo
safe snapshots archive
safe verify archive --full
safe restore archive demo@latest --into /srv/demo-recovered
safe recovery-export
```

Record the recovery generation digest returned by the last command outside the worker. A second run on an unchanged tree should report reused bytes. Inspect the restored files and metadata. The destination must be a **new absolute directory**. Restoring different owners requires suitable privileges on the recovery host. S3 restore uses an empty `s3://bucket/prefix/` and the `default` destination profile. A failed restore can leave partial output. Retry in a fresh location.

### Secrets

Use `safe keychain init` once with writable, protected paths on a provisioning host. It creates a new bundle and private identity without overwriting existing files. Mount the identity read-only at runtime. A YAML key reference automatically uses the default bundle and unlock paths unless overridden. Use `safe keychain put NAME < private-file` and `safe keychain list`. S3 credential entries contain JSON with `access_key_id`, `secret_access_key` and optional `session_token`. Run `safe recovery-export` after secret changes and preserve the returned digest. A standalone keychain edit does not itself upload the changes.

## Continuous service

Run `safe serve` or `docker compose up -d safe`. Use `--allow-hooks` only for operator-reviewed configurations. Review all includes and pin a trusted release before giving the reader broad filesystem access. Hooks execute as the source user. Arrange an independent restart timer for any hook that suspends an application. A live file traversal cannot guarantee consistency of a running database.

If an `after` hook fails during a backup or on startup, look for `cleanup_failed` on stderr. This error includes the source and a retry command even when no integrations are configured. Check the affected service immediately. Resolve the cause, then run `safe cleanup SOURCE --allow-hooks` with the same configuration and state volume. Safe keeps the cleanup journal and blocks that source until cleanup succeeds.

Signal the scheduler with SIGHUP to reload. Changing listener addresses, keychain paths, global bandwidth or concurrency requires restart. Configure the [private metrics endpoint](operations.md#metrics) and an [external heartbeat](integrations.md). The scheduler writes machine-readable output to stderr. Do not publish private metrics or administrator sockets.

```sh
safe holds archive
safe approve demo FULL_ID
safe reject demo FULL_ID
safe cleanup demo --allow-hooks
safe prune archive
```

Approve or reject one held snapshot, never both. Prune is a preview unless invoked with `--apply --maintenance-file /path/to/maintenance.json`. Use separately provisioned S3 credentials, run a full verification first and exclude other coordinators. Unreferenced payloads from retired snapshots have a 24-hour grace period. Run maintenance again after that period. The current collector conservatively retains retired manifests and orphan uploads. Monitor their cost.

## Optional downloads

Set `share.url` to the exact HTTPS origin and explicitly allow sources. Run the gateway separately using `docker compose --profile share up -d` behind TLS. Disable proxy caching and response buffering. The gateway only mounts the restricted socket directory. The following commands run on the worker with its private state volume.

```sh
safe share demo@latest --path /reports --ttl 15m
safe share demo@latest --all --ttl 1h
safe shares
safe revoke GRANT_ID
```

Full export requires explicit `--all`. Anyone holding the link and separate secret can redeem once. Deliver them separately. A browser export contains regular files or S3 payloads and per-object JSON metadata. It omits links and filesystem-specific metadata. Use private restore for a complete file tree. An active grant blocks exclusive maintenance for its store. Worker restart invalidates grants.

## Clean-machine recovery

For a bundle, pass the independently saved 64-character digest or the decoded object key returned by `safe recovery-export` (without JSON quotes).

Use a store-only YAML with the original store name, S3 profile, prefix and deduplication scope. Point `repository.identity.file` at the offline key on a trusted machine. Supply independently recovered S3 read access. Never run restored hooks automatically.

```sh
safe recover archive -c recovery.yaml
safe recover archive FULL_ID --into /recovery/tree -c recovery.yaml
safe recover archive --bundle TRUSTED_DIGEST --into /recovery/config -c recovery.yaml
```

The final command checks the independently retained digest, decrypts the bundle, writes a merged YAML for review and optionally re-encrypts the keychain with a fresh identity. Move the new identity out of the recovered directory to its own protected mount. Manually provision omitted environment variables, profile files, known hosts and scripts. Keep the original worker fenced off until review is complete. See [recovery](recovery.md).

## Current boundaries

- A snapshot is a file tree or a scan of current S3 objects. It does not reinstall the OS, coordinate multiple sources atomically, preserve prior S3 versions or recreate bucket policies.
- The payload path uses bounded blocks. Metadata for histories, directory listings and hard links uses memory proportional to the number of entries. Verification can revisit a shared block more than once. S3 restore uses up to 10,000 parts of up to 5 GiB each. Safe rounds the part size up to a multiple of 8 MiB. Check your provider’s object size limit before restoring large objects.
- This release does not automate provider immutability, key rotation, trusted external checkpoints or disaster recovery access to the cloud account. Keep an independent copy.
