<img src="docs/assets/banner.svg" alt="xlsft’s safe. Declarative lightweight snapshots for servers and more." width="100%">

[![CI](https://github.com/xlsft/safe/actions/workflows/build.yaml/badge.svg?branch=main)](https://github.com/xlsft/safe/actions/workflows/build.yaml)
[![Go](https://img.shields.io/github/go-mod/go-version/xlsft/safe?logo=go&logoColor=white&color=087990)](go.mod)
[![Container](https://img.shields.io/badge/ghcr.io-xlsft%2Fsafe-2b7fff?logo=docker&logoColor=white)](https://github.com/xlsft/safe/pkgs/container/safe)
[![Releases](https://img.shields.io/badge/downloads-releases-2b7fff)](https://github.com/xlsft/safe/releases)

**Safe** takes encrypted snapshots of local files, remote servers over SSH and S3 buckets. Write a schedule in YAML, keep the snapshots in S3 and restore any version by its ID. You can also share a single folder with a link that expires.

**Upgrading from 0.1 or 0.2?** If you use `recovery`, [confirm the original offline recipient](docs/recovery.md#confirming-an-existing-recipient-after-an-upgrade) for each existing store before restarting the worker. Run a fresh `safe verify archive --full` before applying retention. Substitute your store name for `archive`.

## Quick start

**1. Check a plan.** Run this in an empty directory with Docker. Safe checks the YAML and source references offline. You don't need an AWS account or an SSH key.

```sh
curl -fsSLO https://raw.githubusercontent.com/xlsft/safe/main/safe.yaml
docker run --rm -v "$PWD/safe.yaml:/etc/safe/safe.yaml:ro" ghcr.io/xlsft/safe:edge validate
```

The [example](safe.yaml) backs up a server at 02:00 UTC and an uploads bucket every six hours. You should see `{"sources":2,"stores":1}`.

**2. Back up a directory.** [Install the CLI](#installation). Use a dedicated S3 bucket with conditional writes and an AWS profile named `offsite`. Replace `example-backups` below. Keep the key somewhere you can reach if this machine fails.

```sh
mkdir safe-demo && cd safe-demo
mkdir files
echo "Hello, Safe" > files/hello.txt
safe keygen --out archive.agekey
```

Save this as `safe.yaml` in `safe-demo`. Use the absolute path printed by `pwd` in place of `/path/to/safe-demo`.

```yaml
runtime:
  state: /path/to/safe-demo/state
  cache: /path/to/safe-demo/cache

stores:
  archive:
    s3: {profile: offsite, bucket: example-backups, prefix: demo/}
    repository:
      identity: {file: /path/to/safe-demo/archive.agekey}

sources:
  files:
    server: {local: true, root: /path/to/safe-demo/files}
    to: archive
    schedule: {every: 6h}
    tags: 10
```

```sh
safe validate
safe init archive
safe run files
```

**3. Restore it.** Choose a fresh directory and compare the result with the original.

```sh
safe restore archive files@latest --into "$PWD/restored"
cmp files/hello.txt restored/hello.txt
```

If the files match, `cmp` prints nothing. Edit the file and run `safe run files` again. Use `safe snapshots archive` to find the earlier version. Start `safe serve` when you're ready to run the schedule.

[Installation](#installation) · [Sources](#sources) · [Commands](#commands) · [Configuration](docs/configuration.md) · [Recovery](docs/recovery.md) · [Go API](#embed-safe)

## Installation

### Docker

The [image](https://github.com/xlsft/safe/pkgs/container/safe) runs on Linux amd64 and arm64. Use the [Compose file](compose.yaml) and [deployment guide](docs/runbook.md) for a persistent worker. Pin a tested image digest for a long-running installation.

```sh
docker run --rm ghcr.io/xlsft/safe:edge version
```

### Go

```sh
go install github.com/xlsft/safe/cmd/safe@main
safe version
```

### macOS and Linux

Once a [tagged release](https://github.com/xlsft/safe/releases) is available, download the archive for your platform or use the installer. It checks SHA-256 before replacing `~/.local/bin/safe`. Set `INSTALL_DIR` to choose a different location.

```sh
curl -fsSL https://raw.githubusercontent.com/xlsft/safe/main/install.sh | bash
```

## Sources

Add either entry under `sources` in the plan above. Install the matching Safe binary on the SSH host. The worker starts `safe read` over SSH for each capture. Only the worker needs access to the archive.

```yaml
web:
  server:
    host: backup@web.example.org
    include: [/etc, /srv]
    exclude: [/srv/cache]
  to: archive
  schedule: {cron: "0 2 * * *"}
  tags: 30

uploads:
  s3: {profile: production, bucket: example-uploads, prefix: media/}
  to: archive
  schedule: {every: 6h}
  tags: 8
  keep: {daily: 30, monthly: 12}
```

Each snapshot describes a complete selection. Safe reuses identical blocks in the archive. It can still read the whole source on each run. For live databases, use a consistent filesystem snapshot or [capture hooks](docs/configuration.md#capture-hooks).

## Safe Network

Already running Safe on several machines? [Join them in a private network](docs/network.md) and send snapshots to one receiver. Each host keeps its own YAML. Only the receiver needs access to the archive.

```sh
safe nodes
safe run gitlab/system
safe status gitlab/system
```

## Commands

| Task | Command |
| --- | --- |
| Inspect a source | `safe plan web` |
| Run a backup | `safe run web` |
| Find a snapshot | `safe snapshots archive` |
| Restore a version | `safe restore archive web@91c8f0a94e21 --into /recovery/web` |
| Check all stored data | `safe verify archive --full` |
| Review suspicious changes | `safe holds archive` |
| Preview cleanup | `safe prune archive` |
| Share a folder with the [gateway](docs/sharing.md) | `safe share web@latest --path /srv/docs --ttl 15m` |
| Revoke a download | `safe revoke ID` |

Run `safe help` for all commands. A snapshot of a file tree omits boot sectors and partition tables. A bucket snapshot records the current objects in the selected prefix. **Test a restore before relying on Safe.** See [current limits](docs/runbook.md#current-boundaries).

## Embed Safe

From a Go function that receives a context and returns an error, import `github.com/xlsft/safe` and `github.com/xlsft/safe/config`.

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
_, err = app.Run(ctx, "files")
return err
```

## Learn more

[Full example](examples/fleet/safe.yaml) · [Operations](docs/operations.md) · [Integrations](docs/integrations.md) · [Architecture](docs/architecture.md) · [Contributing](CONTRIBUTING.md)
