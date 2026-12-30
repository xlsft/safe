# Keys and disaster recovery

**Proposal.** Data recovery and restarting scheduled backups have different dependencies. Recovering existing data must work without SSH, incoming bucket credentials, the original machine or access to its identity provider.

## Keychain

`keychain.file` is the absolute path to an encrypted local secret bundle. `keychain.identity` points to a separate mounted age X25519 private identity. Both are required when enabled. Refuse matching paths, insecure permissions and private identities inside the state or cache directories. Never store this unlock key inside the bundle. Exclude both from self-capture. Provision and rotate them independently of the image.

Every secret reference selects exactly one source, for example `{file: /run/secrets/archive.agekey}`, `{env: SAFE_TOKEN}` or `{key: ssh_gitlab}`. Files use absolute paths. Environment names and keychain entry names are references only. Embedded hosts can inject a resolver. A key reference requires an enabled keychain. Missing or malformed values fail the dependent operation. No fallback to a broader identity.

- `server.identity` resolves to one SSH private key. Use a scoped, short-lived agent or protected descriptor. Verify host keys separately. Never forward the agent. An absent identity uses the configured SSH client.
- `s3.credentials` resolves to a credential set with `access_key_id`, `secret_access_key` and optional `session_token`. Use distinct entries for source reads and destination writes. Retain the profile for region and endpoint configuration. Keep destructive maintenance credentials off the normal worker.
- `repository.identity` resolves to a dedicated age private identity. It is independent of S3 login and of the local keychain unlock identity.

Use the maintained [age Go library](https://pkg.go.dev/filippo.io/age) for the encrypted bundle and key envelopes. Load only for authorized operations. Replace bundles atomically after verification. Never return secret values through logs, plans, metrics, notifications, hooks, command arguments or downloads. Local key management uses an operator terminal or protected stdin. Never expose it on the public gateway.

A stolen encrypted file alone should be insufficient. A running worker must be able to use its keys. Compromise of that worker can expose them. Enforce least privilege on each target, using a restricted account and [OpenSSH forced commands](https://man.openbsd.org/sshd.8) where possible. A read-only forced command cannot also run arbitrary hooks. Use an audited allowlist for specific scripts. Storing an unrestricted root key in a keychain leaves its remote privileges unchanged.
