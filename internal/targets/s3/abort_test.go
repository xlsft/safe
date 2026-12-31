package s3

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestRestoreReportsAbortFailure(t *testing.T) {
	c := stub(func(r *http.Request) *http.Response {
		q := r.URL.Query()
		if q.Has("uploads") {
			return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>cleanup-id</UploadId></InitiateMultipartUploadResult>")
		}
		if q.Get("uploadId") != "cleanup-id" {
			t.Fatal("wrong upload ID")
		}
		if r.Method == "DELETE" {
			return s3test.Response(403, "<Error><Code>AbortDenied</Code></Error>")
		}
		if q.Get("partNumber") == "2" {
			return s3test.Response(403, "<Error><Code>PartDenied</Code></Error>")
		}
		res := s3test.Response(200, "")
		res.Header.Set("ETag", "part1")
		return res
	})
	v := repo.Entry{Kind: "object", Path: []byte("key"), Size: 8<<20 + 1}
	err := c.Restore(t.Context(), v, bytes.NewReader(make([]byte, v.Size)), "")
	for _, want := range []string{"PartDenied", "AbortDenied", "cleanup-id"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}
