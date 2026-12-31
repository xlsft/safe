#!/usr/bin/env bash
set -euo pipefail
version=${1:?pass the tag used by release.sh}
export FIXTURE="$PWD/dist/$version"
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
export INSTALL_DIR="$stage/Install dir"
cat > "$stage/curl" <<'MOCK'
#!/usr/bin/env bash
set -eu
cp "$FIXTURE/${4##*/}" "$6"
if [[ ${CORRUPT:-0} == 1 && $4 == *.gz ]]; then printf broken >>"$6"; fi
MOCK
chmod +x "$stage/curl"
export PATH="$stage:$PATH"
bash install.sh
bash install.sh
[[ $("$INSTALL_DIR/safe" version) == "$version" ]]
mkdir "$stage/unpacked"
tar -xzf "$FIXTURE/safe_${version#v}_linux_amd64.tar.gz" -C "$stage/unpacked" examples
for plan in fleet/safe network/vault network/gitlab; do
    "$INSTALL_DIR/safe" validate -c "$stage/unpacked/examples/$plan.yaml" >/dev/null
done
cp "$INSTALL_DIR/safe" "$stage/before"
if CORRUPT=1 bash install.sh 2>"$stage/error"; then
    echo "Accepted a corrupt archive" >&2
    exit 1
fi
grep -q 'failed SHA-256 verification' "$stage/error"
cmp "$stage/before" "$INSTALL_DIR/safe"
