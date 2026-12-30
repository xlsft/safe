#!/usr/bin/env bash
set -euo pipefail

# Use a fresh, loopback-only Moto server. Never reuse an occupied port.
tmp=$(mktemp -d)
moto_server -H 127.0.0.1 -p 15983 > "$tmp/moto.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; rm -rf -- "$tmp"' EXIT
export SAFE_TEST_S3=http://127.0.0.1:15983 SAFE_TEST_SSH=1
for _ in {1..30}; do
    if ! kill -0 "$pid" 2>/dev/null; then cat "$tmp/moto.log"; exit 1; fi
    if grep -q 'Running on http://127.0.0.1:15983' "$tmp/moto.log"; then break; fi
    sleep 1
done
grep -q 'Running on http://127.0.0.1:15983' "$tmp/moto.log" || { cat "$tmp/moto.log"; exit 1; }
go test -count=1 -race -coverpkg=./... -coverprofile="$tmp/coverage.out" ./...
python3 scripts/coverage.py "$tmp/coverage.out" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
