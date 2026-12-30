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
    server: {local: true, root: /source}
    to: archive
    schedule: {every: 5m}
    tags: 2
END
sed -i "s/RUN/$(cat /proc/sys/kernel/random/uuid)/" safe.yaml
safe validate
safe keygen --out /small/id >/dev/null
dd if=/dev/urandom of=/source/large bs=1M count=48
safe init archive
safe run local
safe verify archive --full
safe restore archive local@latest --into /output/recovered
cmp /source/large /output/recovered/large
df -h /small
