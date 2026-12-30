# Safe

Schedule server file backups and S3 bucket snapshots in YAML. Keep the snapshots in an independent S3 store.

**Design draft.** This repository describes the proposed configuration for a small Go application. There is no backup or restore executable yet.

```yaml
stores:
  archive:
    s3: {profile: offsite, bucket: example-backups}

targets:
  web:
    server: {host: web.example.org}
  uploads:
    s3: {profile: production, bucket: example-uploads}

backups:
  nightly:
    targets: [web]
    to: archive
    cron: "0 2 * * *"
    keep: {daily: 14, weekly: 8, monthly: 12}

  frequent:
    targets: [uploads]
    to: archive
    every: 6h
    keep: {last: 8, daily: 30}
```

- **Targets** describe what to read. A server starts at `/` over SSH. An S3 target covers a bucket or a prefix.
- **Stores** describe where to write. Use a separate S3 account and keep credentials outside YAML.
- **Backups** group targets that share a schedule, destination and retention policy. Each target has its own recovery history.

The example runs at 02:00 UTC for the server and every six hours for uploads. Deleting a source object leaves earlier snapshots intact. A file walk of a running database needs extra care. See [consistency limits](docs/configuration.md#consistency-and-recovery).

Start with [one file](safe.yaml) or [a fleet with separate target files](examples/fleet/safe.yaml). Read the [YAML reference](docs/configuration.md).
