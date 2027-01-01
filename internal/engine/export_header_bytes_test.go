package engine

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestObjectHeaderBytesExportAndRestore(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	store, _, err := f.store(ctx, f.Config(), "archive", nil)
	must(t, err)
	bucket := store.Config.Bucket
	const want = "attachment; filename=\"caf\xe9.txt\""
	_, err = store.API.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &bucket, Key: aws.String("files/test"), Body: strings.NewReader("abc"),
		ContentDisposition: aws.String(want),
	})
	must(t, err)
	_, err = f.Run(ctx, "files")
	must(t, err)
	x, err := f.Export(ctx, "files@latest", "")
	must(t, err)
	var out bytes.Buffer
	err = x.WriteRange(ctx, &out, 0, x.Size)
	x.Close()
	must(t, err)
	tr := tar.NewReader(&out)
	h, err := tr.Next()
	must(t, err)
	if h.Name != "objects/000000000001.json" {
		t.Fatal(h.Name)
	}
	var meta repo.Entry
	must(t, json.NewDecoder(tr).Decode(&meta))
	if got := meta.Headers["disposition"]; got != want {
		t.Errorf("exported disposition = %q, want %q", got, want)
	}
	must(t, f.Restore(ctx, "archive", "files@latest", "s3://"+bucket+"/restored/"))
	obj, err := store.API.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: aws.String("restored/test")})
	must(t, err)
	if got := aws.ToString(obj.ContentDisposition); got != want {
		t.Errorf("restored disposition = %q, want %q", got, want)
	}
}
