# Safe

Schedule server file backups and S3 bucket snapshots in YAML. Keep encrypted, deduplicated snapshots in an independent S3 store. The Go engine owns the storage format and restore path.

**Pre-release.** Build the CLI with `go build -o safe ./cmd/safe` or embed `github.com/xlsft/safe`. Read the [deployment and recovery guide](docs/runbook.md) before using the image. Run a clean-host recovery drill on test data first.

```sh
go run ./cmd/safe validate -c examples/fleet/safe.yaml
docker run --rm ghcr.io/xlsft/safe:edge version
```

```yaml
stores:
  archive:
    s3: {profile: offsite, bucket: example-backups}
    repository:
      deduplication: store
      compression: auto
      identity: {file: /run/secrets/archive.agekey}

sources:
  web:
    server: {host: backup@web.example.org}
    to: archive
    schedule: {cron: "0 2 * * *"}
    tags: 30

  uploads:
    s3: {profile: production, bucket: example-uploads}
    to: archive
    schedule: {every: 6h}
    tags: 8
    keep: {daily: 30}
```

- **Stores** name S3 destinations. Use a separate S3 account and keep credentials outside YAML.
- **Sources** define what to read, where to send it (`to`), when to run (`schedule`) and how many hash tags to expose (`tags`). Optional `keep` rules preserve older recovery points. Each source has its own history.

For a server running Safe directly, replace the SSH line with `server: {local: true}`. Both methods support `root` and `exclude`.

The server has 30 hash tags. `web@latest` points at the newest, and a reference such as `web@91c8f0a94e21` selects a specific snapshot. See [snapshot selectors](docs/configuration.md#snapshot-selectors).

The example runs at 02:00 UTC for the server and every six hours for uploads. Deleting a source object leaves earlier snapshots intact. A file walk of a running database needs extra care. See [consistency limits](docs/configuration.md#consistency-and-recovery).

Start with [one file](safe.yaml) or [a fleet with separate source files](examples/fleet/safe.yaml). Read the [YAML reference](docs/configuration.md), the [operations guide](docs/operations.md), the [Docker and embedded Go architecture proposal](docs/architecture.md) and [temporary downloads](docs/sharing.md).
