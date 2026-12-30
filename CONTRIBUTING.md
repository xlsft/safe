# Contributing to Safe

Use a disposable source and a private test prefix. Remove credentials, download tokens, private hostnames and personal paths from reports. For a bug, include a minimal reproduction and the output of `safe version`.

## Development

```sh
go vet ./...
go test -race ./...
go run ./cmd/safe validate -c examples/fleet/safe.yaml
```

Keep commits small. Use a conventional subject such as `fix(restore): preserve file mode`. Run `npm ci --prefix .github/commitlint --ignore-scripts`, then check your branch with `(cd .github/commitlint && npx --no-install commitlint --from origin/main --to HEAD)`. The PR title follows the same rules.

Keep the schema and embedded copy in sync with `go generate ./config`. Include both success and failure cases for format changes. Verify that existing snapshots remain readable.

## Releases

Merge the reviewed PR and tag the tested main commit with a stable version such as `v0.1.0`. The tag must match `vMAJOR.MINOR.PATCH`. CI builds and checks four archives, installs twice, rejects a corrupt download, tests a small Linux worker and publishes the multi-platform image. GitHub Releases receives the binaries, checksums and generated notes only after the image succeeds. A push to main updates the development image. Pull requests never publish.

To check packaging locally, run `bash scripts/release.sh v0.0.0` and `bash scripts/test-installer.sh v0.0.0`. These commands only write local build and test files.
