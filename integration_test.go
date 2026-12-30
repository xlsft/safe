package safe_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/transport/s3client"

	"github.com/xlsft/safe/internal/repository"
)

func TestS3RoundTrip(t *testing.T) {
	endpoint := os.Getenv("SAFE_TEST_S3")
	if endpoint == "" {
		t.Skip("set SAFE_TEST_S3 to an ephemeral loopback S3 server")
	}
	if !strings.HasPrefix(endpoint, "http://127.0.0.1:") {
		t.Fatal("loopback server required")
	}
	d := t.TempDir()
	write := func(p string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, p), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	write("aws", []byte("[default]\nregion = us-east-1\naws_access_key_id = test\naws_secret_access_key = test\nendpoint_url = "+endpoint+"\n"))
	t.Setenv("AWS_CONFIG_FILE", d+"/aws")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", d+"/empty")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_ENDPOINT_URL_S3", endpoint)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	id, e := age.GenerateX25519Identity()
	must(e)
	offline, e := age.GenerateX25519Identity()
	must(e)
	write("online", []byte(id.String()))
	write("offline", []byte(offline.String()))
	write("recovery.pub", []byte(offline.Recipient().String()))
	suf := repository.Nonce()[:12]
	ctx := t.Context()
	client, e := s3client.New(ctx, config.S3{Profile: "default"}, nil)
	must(e)
	for _, p := range []string{"archive", "files", "restore"} {
		_, e = client.API.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(p + suf)})
		must(e)
	}
	must(os.Mkdir(d+"/source", 0700))
	data := bytes.Repeat([]byte("hello world\n"), 850000)
	write("source/file", data)
	for _, key := range []string{"dir/a", "dir/../odd", "dir/empty/"} {
		b := data
		if strings.HasSuffix(key, "/") {
			b = nil
		}
		_, e = client.API.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("files" + suf), Key: &key, Body: bytes.NewReader(b)})
		must(e)
	}
	write("config.yaml", fmt.Appendf(nil, `runtime: {state: "%[1]s/state", cache: "%[1]s/cache"}
stores:
  archive:
    s3: {profile: default, bucket: archive%[2]s}
    repository: {block: 1MiB, identity: {file: "%[1]s/online"}}
recovery: {to: archive, recipient: "%[1]s/recovery.pub"}
sources:
  web:
    server: {local: true, root: "%[1]s/source"}
    schedule: {every: 1h}
    guard: {max_deletion: 20%%}
    to: archive
    tags: 1
  files:
    s3: {profile: default, bucket: files%[2]s, prefix: dir/}
    schedule: {every: 1h}
    to: archive
`, d, suf))
	c, e := config.Load(d + "/config.yaml")
	must(e)
	app, e := safe.Open(ctx, c, safe.Options{})
	must(e)
	must(app.Init(ctx, "archive"))
	bundle, e := app.ExportRecovery(ctx)
	must(e)
	first, e := app.Run(ctx, "web")
	must(e)
	second, e := app.Run(ctx, "web")
	must(e)
	if second.Uploaded != 0 || second.Reused != int64(len(data)) {
		t.Fatal("dedup")
	}
	exp, e := app.Export(ctx, "web@latest", "/file")
	must(e)
	var full, tail bytes.Buffer
	must(exp.WriteRange(ctx, &full, 0, exp.Size))
	must(exp.WriteRange(ctx, &tail, 4097, exp.Size-4097))
	if !bytes.Equal(full.Bytes()[4097:], tail.Bytes()) {
		t.Fatal("range mismatch")
	}
	tr := tar.NewReader(&full)
	header, e := tr.Next()
	must(e)
	gotData, e := io.ReadAll(tr)
	must(e)
	if header.Name != "file" || !bytes.Equal(gotData, data) {
		t.Fatal("tar mismatch")
	}
	exp.Close()
	must(os.Remove(d + "/source/file"))
	held, e := app.Run(ctx, "web")
	if !errors.Is(e, safe.ErrHeld) {
		t.Fatal(e)
	}
	must(app.Review(ctx, "web", held.ID, false))
	snap, e := app.Run(ctx, "files")
	must(e)
	must(app.Close())
	must(os.Remove(d + "/online"))
	st := c.Stores["archive"]
	st.Repository.Identity.File = d + "/offline"
	c.Stores["archive"] = st
	app, e = safe.Open(context.Background(), c, safe.Options{})
	must(e)
	defer app.Close()
	digest := strings.TrimSuffix(strings.TrimPrefix(bundle, "v1/recovery/"), ".age")
	must(app.RecoverBundle(ctx, "archive", digest, d+"/emergency"))
	if _, e := config.Load(d + "/emergency/safe.yaml"); e != nil {
		t.Fatal(e)
	}
	must(app.Restore(ctx, "archive", first.ID, d+"/dest"))
	got, e := os.ReadFile(d + "/dest/file")
	must(e)
	if !bytes.Equal(got, data) {
		t.Fatal("file mismatch")
	}
	must(app.Restore(ctx, "archive", snap.ID, "s3://restore"+suf+"/test/"))
	for _, key := range []string{"test/a", "test/../odd", "test/empty/"} {
		obj, e := client.API.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("restore" + suf), Key: &key})
		must(e)
		got, e := io.ReadAll(obj.Body)
		obj.Body.Close()
		must(e)
		if strings.HasSuffix(key, "/") {
			if len(got) != 0 {
				t.Fatal(key)
			}
		} else if !bytes.Equal(got, data) {
			t.Fatal(key)
		}
	}
}
