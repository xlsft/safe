package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestGetChargesPayloadRead(t *testing.T) {
	const payload = "abc"
	for _, mode := range []string{"known", "chunked", "truncated", "stop"} {
		t.Run(mode, func(t *testing.T) {
			c := stub(func(*http.Request) *http.Response {
				r := s3test.Response(http.StatusOK, payload)
				if mode == "truncated" {
					r.Body = io.NopCloser(io.MultiReader(strings.NewReader("a"), iotest.ErrReader(io.ErrUnexpectedEOF)))
				} else if mode != "known" {
					r.Header.Del("Content-Length")
					r.ContentLength = -1
					r.TransferEncoding = []string{"chunked"}
				}
				return r
			})
			var charged int
			c.Wait = func(_ context.Context, n int) error {
				charged += n
				if mode == "stop" && n > 0 {
					return io.ErrClosedPipe
				}
				return nil
			}
			got, err := c.Get(t.Context(), "k", 8)
			if mode == "truncated" {
				if !errors.Is(err, io.ErrUnexpectedEOF) || charged != 1 {
					t.Fatalf("charged %d, error %v", charged, err)
				}
				return
			}
			if charged != len(payload) {
				t.Fatalf("charged %d for %d bytes", charged, len(payload))
			}
			if mode == "stop" {
				if !errors.Is(err, io.ErrClosedPipe) || got != nil {
					t.Fatalf("got %q, error %v", got, err)
				}
			} else if err != nil || string(got) != payload {
				t.Fatalf("got %q, error %v", got, err)
			}
		})
	}
}
