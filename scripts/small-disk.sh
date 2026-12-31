set -eu
cd /small
export AWS_CONFIG_FILE=/small/awstest
cat > awstest <<'END'
[default]
region = us-east-1
aws_access_key_id = test
aws_secret_access_key = test
endpoint_url = http://127.0.0.1:15983
END
cat > safe.yaml <<'END'
runtime: {state: /small/state, cache: /small/cache}
limits: {disk: {max: 3MiB, reserve: 2MiB}}
stores:
  archive:
    s3: {profile: default, bucket: safe-loop-test, prefix: RUN/}
    repository:
      block: 1MiB
      identity: {file: /small/id}
sources:
  local:
    server: {local: true, root: /source/tree}
    to: archive
    schedule: {every: 5m}
    tags: 2
END
sed -i "s/RUN/$(cat /proc/sys/kernel/random/uuid)/" safe.yaml
safe validate
safe keygen --out /small/id >/dev/null
mkdir /source/tree
dd if=/dev/urandom of=/source/tree/large bs=1M count=48
safe init archive
safe run local
safe verify archive --full
safe restore archive local@latest --into /output/recovered
cmp /source/tree/large /output/recovered/large
df -h /small
# A non-root worker cannot restore the owner of a root-owned source mount.
sed -i 's|root: /source/tree}|root: /source, exclude: [/tree]}|;s|  local:|  mount:|' safe.yaml
if safe run mount > /small/empty; then
  echo 'empty selection unexpectedly published' >&2
  exit 1
fi
grep -q '"Reason":"empty"' /small/empty
# Keep the mount owner test independent of the empty-tree guard.
sed -i 's|  mount:|  ownership:|' safe.yaml
printf 'owner test' > /source/marker
safe run ownership
if safe restore archive ownership@latest --into /output/foreign 2>/small/failure; then
  echo 'expected restoring a foreign owner to fail' >&2
  exit 1
fi
grep -q 'operation not permitted' /small/failure
