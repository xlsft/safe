#!/bin/sh
set -eu
mkdir -p dist
for arch in amd64 arm64; do
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION:-dev}" -o "dist/safe-$arch" ./cmd/safe
done

