package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/xlsft/safe"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	s3target "github.com/xlsft/safe/internal/targets/s3"
)

func TestLegacyRecoveryConfirmation(t *testing.T) {
	d := setupS3(t)
	ctx := t.Context()
	c, e := config.Load("safe.yaml")
	must(t, e)
	bucket := c.Stores["archive"].S3.Bucket
	worker := fmt.Sprintf(`stores:
  archive:
    s3: {profile: default, bucket: %s, prefix: legacy/}
    repository: {identity: {file: %s/key}}
sources:
  demo: {server: {local: true, root: %s/source}, to: archive, schedule: {every: 1h}}
recovery: {to: archive, recipient: %s/public}
`, bucket, d, d, d)
	must(t, os.WriteFile("worker.yaml", []byte(worker), 0600))
	c, e = config.Load("worker.yaml")
	must(t, e)
	rescue := fmt.Sprintf(`stores:
  archive:
    s3: {profile: default, bucket: %s, prefix: legacy/}
    repository: {identity: {file: %s/offline}}
`, bucket, d)
	must(t, os.WriteFile("rescue.yaml", []byte(rescue), 0600))

	// Match the original v0.1/v0.2 envelope format, without recipients.
	client, e := s3target.New(ctx, c.Stores["archive"].S3, nil)
	must(t, e)
	id := repository.Nonce()
	raw, e := json.Marshal(map[string]any{"ID": id, "Encryption": make([]byte, 32), "Content": make([]byte, 32)})
	must(t, e)
	key, e := os.ReadFile("key")
	must(t, e)
	online, e := secret.Identity(key)
	must(t, e)
	offline, e := secret.Public("public")
	must(t, e)
	sealed, e := secret.Seal(raw, online.Recipient(), offline)
	must(t, e)
	digest := fmt.Sprintf("%x", sha256.Sum256(sealed))
	desc, e := json.Marshal(map[string]any{"Version": 1, "Scope": "store", "ID": id, "Envelope": digest})
	must(t, e)
	must(t, client.Create(ctx, "v1/keys/"+digest+".age", sealed))
	must(t, client.Create(ctx, "v1/store.json", desc))

	rejected(t, "recovery-export", "-c", "worker.yaml")
	rejected(t, "recovery-confirm", "archive", "-c", "worker.yaml")
	rejected(t, "recovery-confirm", "-c", "rescue.yaml")
	rejected(t, "recovery-confirm", "unknown", "-c", "rescue.yaml")
	for range 2 {
		var got string
		must(t, json.Unmarshal(invoke(t, "recovery-confirm", "archive", "-c", "rescue.yaml"), &got))
		if got != id {
			t.Fatal("wrong repository confirmed")
		}
	}
	must(t, os.Remove("offline"))
	invoke(t, "recovery-export", "-c", "worker.yaml")
	// Scheduler reload performs another export with only worker credentials.
	app, e := safe.Open(ctx, c, safe.Options{})
	must(t, e)
	defer app.Close()
	must(t, app.Reload(ctx, c))
	must(t, os.WriteFile("public", []byte(online.Recipient().String()), 0600))
	rejected(t, "recovery-export", "-c", "worker.yaml")
}
