package bucket

import (
	"io"
	"net/http"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestCaptureMissingMetadata(t *testing.T) {
	for _, method := range []string{"HEAD", "GET", "none"} {
		t.Run(method, func(t *testing.T) {
			c := s3test.New(func(r *http.Request) *http.Response {
				if r.URL.Query().Has("list-type") {
					return s3test.Response(200, "<ListBucketResult><Contents><Key>p/a</Key></Contents></ListBucketResult>")
				}
				res := s3test.Response(200, "")
				res.Header.Set("ETag", "pinned")
				res.Header.Set("X-Amz-Meta-Visible", "ok")
				res.Header.Set("X-Amz-Missing-Meta", "0")
				if r.Method == method {
					res.Header.Set("X-Amz-Missing-Meta", "1")
				}
				return res
			})
			captured := false
			err := Capture(t.Context(), c, func(v repo.Entry, _ io.Reader) error {
				captured = v.Metadata["visible"] == "ok"
				return nil
			})
			if method == "none" {
				if err != nil || !captured {
					t.Fatal(captured, err)
				}
			} else if captured || err == nil || !strings.Contains(err.Error(), "metadata") {
				t.Fatal(captured, err)
			}
		})
	}
}
