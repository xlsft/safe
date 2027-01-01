package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/credentials"
	sdk "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/transport/s3client"
)

func uploadRetryStore(t *testing.T, serve http.HandlerFunc) *Store {
	server := httptest.NewServer(serve)
	t.Cleanup(server.Close)
	api := sdk.NewFromConfig(aws.Config{
		Region: "us-east-1", BaseEndpoint: &server.URL,
		Credentials:      credentials.NewStaticCredentialsProvider("test", "test", ""),
		RetryMaxAttempts: 2,
		Retryer: func() aws.Retryer {
			return retry.AddWithMaxBackoffDelay(retry.NewStandard(), time.Millisecond)
		},
	}, func(o *sdk.Options) { o.UsePathStyle = true })
	return &Store{&s3client.Client{API: api, Config: config.S3{Bucket: "fixture"}}}
}

func TestCreateChargesEachTransmission(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 1<<20)
	for _, mode := range []string{"success", "retry", "denied", "stop"} {
		t.Run(mode, func(t *testing.T) {
			var attempts, sent, charged atomic.Int64
			c := uploadRetryStore(t, func(w http.ResponseWriter, r *http.Request) {
				n, err := io.Copy(io.Discard, r.Body)
				if err != nil && mode != "stop" {
					t.Error(err)
				}
				sent.Add(n)
				if attempts.Add(1) == 1 && mode != "success" || mode == "denied" {
					w.WriteHeader(http.StatusServiceUnavailable)
					io.WriteString(w, "<Error><Code>SlowDown</Code></Error>")
				}
			})
			c.Wait = func(_ context.Context, n int) error {
				if n > 128<<10 {
					t.Errorf("unbounded write of %d bytes", n)
				}
				if mode == "stop" && n > 0 && charged.Load() == int64(len(payload)) {
					return io.ErrClosedPipe
				}
				charged.Add(int64(n))
				return nil
			}
			err := c.Create(t.Context(), "v1/key", payload)
			if mode == "stop" && !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("lost limiter failure: %v", err)
			}
			if (err == nil) != (mode == "success" || mode == "retry") {
				t.Fatalf("error %v", err)
			}
			want := int64(len(payload))
			if mode == "retry" || mode == "denied" {
				want *= 2
			}
			if sent.Load() != want || charged.Load() != want {
				t.Fatalf("sent %d, charged %d, want %d", sent.Load(), charged.Load(), want)
			}
		})
	}
}
