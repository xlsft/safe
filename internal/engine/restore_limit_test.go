package engine

import (
	"bytes"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"golang.org/x/time/rate"
)

func TestRestoreChargesDestinationBandwidth(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	client, _, err := f.store(ctx, c, "archive", nil)
	must(t, err)
	src := c.Sources["files"].S3
	key := src.Prefix + "test"
	const size = 128 << 10
	_, err = client.API.PutObject(ctx, &s3.PutObjectInput{Bucket: &src.Bucket, Key: &key, Body: bytes.NewReader(make([]byte, size))})
	must(t, err)
	_, err = f.Run(ctx, "files")
	must(t, err)
	// A fixed budget reveals payload charges without relying on wall-clock timing.
	// The repository holds only a small compressed block for this object.
	const budget = 1 << 20
	f.global = rate.NewLimiter(0, budget)
	must(t, f.Restore(ctx, "archive", "files@latest", "s3://"+src.Bucket+"/restored/"))
	if used := budget - f.global.Tokens(); used < size {
		t.Fatalf("charged %.0f bytes for a %d-byte restore", used, size)
	}
}
