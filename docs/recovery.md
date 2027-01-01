# Keys and disaster recovery

**Accepted design.** Data recovery and restarting scheduled backups have different dependencies. Recovering existing data must work without SSH, incoming bucket credentials, the original machine or access to its identity provider.

## Keychain

`keychain.file` is the absolute path to an encrypted local secret bundle. `keychain.identity` points to a separate mounted age X25519 private identity. Omit the whole section or either path. The bundle defaults to `<runtime.state>/keychain.age` and the private identity to `/run/secrets/safe.agekey`. Resolve paths after runtime defaults. Only unlock when needed by a key reference or a recovery export. Missing files never trigger silent key regeneration. Explicit `safe keychain init` may create a fresh pair and must refuse to overwrite existing material. Refuse matching paths, insecure permissions and private identities inside the state or cache directories. Never store this unlock key inside the bundle. Exclude both from self-capture. Provision and rotate them independently of the image.

With `recovery.keychain: true`, the running scheduler keeps the keychain entries from the last successful recovery export in memory. After editing entries, send SIGHUP to the scheduler and check that reload succeeded before retiring the previous values. A rejected reload leaves the previous entries active. Running `safe recovery-export` in a different process does not update the scheduler. File, environment and custom resolver references keep their usual lookup behavior.

Every secret reference selects exactly one source, for example `{file: /run/secrets/archive.agekey}`, `{env: SAFE_TOKEN}` or `{key: ssh_gitlab}`. Files use absolute paths. Environment names and keychain entry names are references only. Embedded hosts can inject a resolver. A key reference implicitly selects the keychain. Missing or malformed values fail the dependent operation. No fallback to a broader identity.

- `server.identity` resolves to one SSH private key. Use a scoped, short-lived agent or protected descriptor. Verify host keys separately. Never forward the agent. An absent identity uses the configured SSH client.
- `s3.credentials` resolves to a credential set with `access_key_id`, `secret_access_key` and optional `session_token`. Use distinct entries for source reads and destination writes. Retain the profile for region and endpoint configuration. Keep destructive maintenance credentials off the normal worker.
- `repository.identity` resolves to a dedicated age private identity. It is independent of S3 login and of the local keychain unlock identity.

Use the maintained [age Go library](https://pkg.go.dev/filippo.io/age) for the encrypted bundle and key envelopes. Load only for authorized operations. Replace bundles atomically after verification. Never return secret values through logs, plans, metrics, notifications, hooks, command arguments or downloads. Local key management uses an operator terminal or protected stdin. Never expose it on the public gateway.

A stolen encrypted file alone should be insufficient. A running worker must be able to use its keys. Compromise of that worker can expose them. Enforce least privilege on each target, using a restricted account and [OpenSSH forced commands](https://man.openbsd.org/sshd.8) where possible. A read-only forced command cannot also run arbitrary hooks. Use an audited allowlist for specific scripts. Storing an unrestricted root key in a keychain leaves its remote privileges unchanged.

## Loss of the coordinator

Assume the server, all local volumes, the SSH agent, Safe configuration and the local unlock key are gone. The independent S3 account and an offline operator identity survive. The following policy is optional. Omitting it requires the operator to preserve the repository identity by other means.

```yaml
recovery:
  to: archive
  recipient: /etc/safe/recovery.pub
  keychain: true
```

- `to` selects an existing store for the bootstrap bundle. Store it directly under `v1/recovery/<generation>.age`, outside the snapshot graph and normal pruning.
- `recipient` is an absolute path to one **public** age recipient on the worker. Generate the pair independently. Keep the private identity off the worker and out of its backups. Seal every store's repository keyset to both its working identity and this recipient. Either can unlock it. No second copy of the payload is needed.
- `keychain` defaults to false. True loads the keychain using explicit or default paths and explicitly allows its entries, including any SSH, notification and S3 secrets, to be re-encrypted to the offline recipient. It never exports the worker's unlock key. Without this option reissue credentials to resume backups. File and environment secrets outside the keychain, external scripts, profile files and SSH agent identities are never copied automatically.

### While the installation is healthy

1. Retain an offline record of each S3 endpoint, region, bucket, prefix, repository ID, expected recipient fingerprint, compatible image digest and independently usable S3 account recovery method. Keep MFA recovery codes and the offline private identity independently protected. Test a fresh read-only session. Credentials inside a lost keychain cannot be the only way into S3.
2. Publish and read back the key envelope before committing data under it. Adding recovery later requires an explicit rewrap of every key generation still referenced by retained data. Verify access from an isolated machine before retiring any key. Rotating a password or recipient cannot revoke already captured key material.
3. Export a versioned bundle on initialization and after config, keychain or repository identity changes. Include resolved configuration and includes, store descriptors, profile names, required external dependencies, trusted host fingerprints and optional secret entries. Encrypt before upload. Require an acknowledged bundle before activating changed credentials. Keep the previous generation. An outage leaves the previous plan in effect and triggers an alarm.
4. Public-key encryption alone cannot establish who produced a bundle. Record a trusted generation ID and digest independently, for example through an operator-controlled offline export. Treat unverified newer bundles as untrusted input. Never execute restored hooks or enable sharing automatically.

Initialize the store named by `recovery.to` last. Prepare the keychain first if included. Safe assembles and encrypts the initial bundle, uploads the key envelope and bundle, then reads both back before creating `v1/store.json`. That final conditional write makes the repository visible. If the response is lost, Safe checks for the exact descriptor it prepared.

A failed upload can leave unused encrypted objects. If the descriptor is absent, correct the error and repeat `safe init`. If the descriptor exists, preserve it, check access and verify the repository ID. Run `safe recovery-export` to get a fresh digest for your offline records.

Go applications publishing recovery bundles must pass a complete plan loaded by `config.Load`. After an edit, load the revised YAML again. Export refuses an empty plan or a configuration that no longer matches its merged YAML, including changes to included settings or parent routes.

### Recipient compatibility

Safe records the working and optional recovery recipients inside each new encrypted repository key envelope. Export checks every store before uploading. It refuses a working key, a newly added recipient, or a replacement recipient. Restore the original recipient file to undo an accidental change. Safe has no in-place rewrap command.

### Confirming an existing recipient after an upgrade

v0.1.0 and v0.2.0 envelopes lack the recipient record. Data and existing bundles remain readable with the original identities. New exports require confirmation for each legacy store, including exports at scheduler startup and reload. Complete these steps before restarting the upgraded worker with recovery enabled.

1. Keep old keys, plans and pinned bundles. On a separate trusted recovery machine, prepare a [store-only recovery descriptor](runbook.md#clean-machine-recovery) with the original offline identity. Omit `sources`, `node` and `recovery`. Verify the descriptor, recipient and store location against your independent records. Keep the offline private key off the worker.
2. In addition to normal read access, allow this machine to create objects only under the store's `v1/recovery-confirm/` prefix. Run `safe recovery-confirm archive -c rescue.yaml` for each legacy store, substituting its name for `archive`. Compare the returned repository ID with your records. Remove temporary write access afterwards.
3. On the worker, keep the original public recipient and run `safe recovery-export`. Save the returned digest offsite and test recovery of both a snapshot and the new bundle on the recovery machine. Resume the scheduler.

Confirmation opens the original envelope and writes one encrypted, create-only record tied to the exact descriptor, envelope, repository ID and identity used. You can repeat the command safely. No existing object is rewritten. Legacy envelopes do not label key roles. Using the working identity by mistake cannot authorize export to that same key. Repeat with the original offline identity. The record checks compatibility for trusted operators. A compromised worker with repository keys could fabricate it.

A new identity cannot confirm an old envelope. For a store created without an offline recipient, use a fresh prefix **and an unused store name** with recovery enabled. Verification journals bind each name to one repository ID. Update `sources.*.to` and `recovery.to` in the new plan. Keep the original store in a separate YAML with its original name and keys for past data. On a receiver, existing peer bindings also pin the store. Plan a separate receiver migration before switching destinations. If confirmation must be deferred, explicitly removing the recovery policy allows scheduling without new bundles. Preserve the working identity and configuration independently in that case.

### On a clean machine

1. Use the offline S3 access method. Retrieve the pinned key envelope and verify the store descriptor against the external record. Open it with the offline identity on a trusted recovery machine. The private key stays off the replacement worker.
2. For data only, list receipts with `safe recover archive -c rescue.yaml`. If an unrelated receipt is damaged, use `safe recover archive web@FULL_ID --into /restore -c rescue.yaml` with the exact source and full snapshot ID from your records. This checks the selected publication directly, even with a store-only plan. A bare full ID can also work but may require listing source partitions. A tag or `latest` requires a configured source. Use a fresh destination such as `s3://restore-bucket/prefix/` for objects. The bootstrap bundle and source hosts are unnecessary for this path.
3. To rebuild scheduling, retrieve and validate the encrypted bootstrap bundle. Inspect the plan offline. Generate a new worker identity, rewrap repository keys and provision a new local keychain. Restore authorized entries or issue fresh ones. Recreate external mounts, profiles, SSH trust and hooks. If compromise is suspected, rotate credentials at their issuers before reconnecting.
4. Fence the old worker. Reconcile holds and any interrupted service stops on each host. Rebuild tags from the store. Verify a fresh backup and restore before enabling prune, hooks or the public gateway. Old download links remain invalid.

Test both paths without access to the original disk. Losing all decrypting identities makes recovery impossible. Losing the store itself requires a second independently retained copy. Object Lock remains optional and under the operator's control.
