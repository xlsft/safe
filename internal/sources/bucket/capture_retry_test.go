package bucket

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestCaptureRetryBoundaries(t *testing.T) {
	for _, mode := range []string{"short", "last byte", "trailer", "length", "missing length", "sink", "limiter", "denied"} {
		t.Run(mode, func(t *testing.T) {
			scans := 0
			reset := errors.New("connection reset")
			src := s3test.New(func(r *http.Request) *http.Response {
				if r.URL.Query().Has("list-type") {
					scans++
					return s3test.Response(200, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>p/a</Key></Contents></ListBucketResult>")
				}
				v := s3test.Response(200, "abc")
				v.Header.Set("ETag", `"v1"`)
				if r.Method == "GET" {
					switch mode {
					case "denied":
						return s3test.Response(403, "")
					case "short":
						v.Body = io.NopCloser(strings.NewReader("a"))
					case "last byte":
						v.Body = io.NopCloser(iotest.DataErrReader(io.MultiReader(v.Body, iotest.ErrReader(reset))))
					case "trailer":
						v.Body = io.NopCloser(io.MultiReader(v.Body, iotest.ErrReader(reset)))
					case "length":
						return s3test.Response(200, "x")
					case "missing length":
						v.Header.Del("Content-Length")
						v.ContentLength = -1
					}
				}
				return v
			})
			if mode == "limiter" {
				src.Wait = func(context.Context, int) error { return reset }
			}
			err := RetryScan(t.Context(), 1, func() error {
				return Capture(t.Context(), src, func(v repo.Entry, r io.Reader) error {
					if mode == "sink" {
						return io.ErrUnexpectedEOF
					}
					_, err := io.ReadFull(r, make([]byte, v.Size))
					return err
				})
			})
			want := 2
			switch mode {
			case "sink", "limiter", "denied", "missing length":
				want = 1
			case "last byte", "trailer":
				if !errors.Is(err, reset) {
					t.Fatalf("lost body error: %v", err)
				}
			}
			if err == nil || scans != want {
				t.Fatalf("scans=%d err=%v", scans, err)
			}
		})
	}
}

func TestCaptureRetryCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		scans := 0
		go func() {
			done <- RetryScan(ctx, 2, func() error {
				scans++
				return interrupted{io.ErrUnexpectedEOF}
			})
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || scans != 1 {
			t.Fatal(scans, err)
		}
		if err := RetryScan(ctx, 2, func() error { t.Fatal("started after cancellation"); return nil }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
