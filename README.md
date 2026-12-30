# Safe

Schedule server file backups and S3 bucket snapshots in YAML. Keep the snapshots in an independent S3 store.

**Design draft.** This repository describes the proposed configuration for a small Go application. There is no backup or restore executable yet.

```yaml
stores:
  archive:
    s3: {profile: offsite, bucket: example-backups}
    repository:
      deduplication: store
      compression: auto
      password: {file: /run/secrets/archive}

sources:
  web:
    server: {host: backup@web.example.org}
    to: archive
    schedule: {cron: "0 2 * * *"}
    keep: {daily: 14, weekly: 8, monthly: 12}

  uploads:
    s3: {profile: production, bucket: example-uploads}
    to: archive
    schedule: {every: 6h}
    keep: {last: 8, daily: 30}
```

- **Stores** name S3 destinations. Use a separate S3 account and keep credentials outside YAML.
- **Sources** define what to read, where to send it (`to`), when to run (`schedule`) and which snapshots to retain (`keep`). Each source has its own history.

For a server running Safe directly, replace the SSH line with `server: {local: true}`. Both methods support `root` and `exclude`.

The example runs at 02:00 UTC for the server and every six hours for uploads. Deleting a source object leaves earlier snapshots intact. A file walk of a running database needs extra care. See [consistency limits](docs/configuration.md#consistency-and-recovery).

Start with [one file](safe.yaml) or [a fleet with separate source files](examples/fleet/safe.yaml). Read the [YAML reference](docs/configuration.md), the [Docker and embedded Go architecture proposal](docs/architecture.md) and [temporary downloads](docs/sharing.md).
