# Contributing to Safe

Use a disposable source and a private test prefix. Remove credentials, download tokens, private hostnames and personal paths from reports. For a bug, include a minimal reproduction and the output of `safe version`.

## Development

```sh
go vet ./...
go test -race ./...
go run ./cmd/safe validate -c examples/fleet/safe.yaml
```

For the full CI suite, install OpenSSH and use an isolated Python environment. Leave port 15983 free. Tests start disposable S3 and SSH servers on loopback.

```sh
python3 -m venv .venv
. .venv/bin/activate
pip install 'moto[server,s3]==5.2.7'
bash scripts/test-coverage.sh
```

CI requires 85% statement coverage overall and 95% in each Go package under `internal/`. The combined profile counts each statement once, including paths exercised through the CLI.

Keep commits small. Use a conventional subject such as `fix(restore): preserve file mode`. Run `npm ci --prefix .github/commitlint --ignore-scripts`, then check your branch with `(cd .github/commitlint && npx --no-install commitlint --from origin/main --to HEAD)`. The PR title follows the same rules.

Keep the schema and embedded copy in sync with `go generate ./config`. Include both success and failure cases for format changes. Verify that existing snapshots remain readable.

## Releases

Merge the reviewed PR and tag the tested main commit with a stable version such as `v0.1.0`. The tag must match `vMAJOR.MINOR.PATCH`. CI builds and checks four archives, installs twice, rejects a corrupt download, tests a small Linux worker and publishes the multi-platform image. GitHub Releases receives the binaries, checksums and generated notes only after the image succeeds. A push to main updates the development image. Pull requests never publish.

To check packaging locally, run `bash scripts/release.sh v0.0.0` and `bash scripts/test-installer.sh v0.0.0`. These commands only write local build and test files.
