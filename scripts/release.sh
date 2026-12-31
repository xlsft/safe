#!/usr/bin/env bash
set -euo pipefail
version=${1:?pass a vX.Y.Z tag}
if [[ ! "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
    echo "Expected a release tag such as v0.1.0" >&2
    exit 1
fi

mkdir -p dist
out=$(mktemp -d dist/release.XXXXXXXX)
trap 'rm -rf -- "$out"' EXIT
checksums=(shasum -a 256)
if command -v sha256sum >/dev/null; then checksums=(sha256sum); fi
for os in linux darwin; do
    for arch in amd64 arm64; do
        file="safe_${version#v}_${os}_${arch}.tar.gz"
        GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath \
            -ldflags="-s -w -X main.version=$version" -o "$out/safe" ./cmd/safe
        COPYFILE_DISABLE=1 tar -czf "$out/$file" -C "$out" safe -C "$PWD" safe.yaml safe.schema.json README.md docs examples
        (cd "$out" && "${checksums[@]}" "$file") >> "$out/SHA256SUMS"
    done
done
(cd "$out" && "${checksums[@]}" -c SHA256SUMS)
mkdir -p "dist/$version"
mv "$out"/*.tar.gz "$out/SHA256SUMS" "dist/$version/"
