package bucket

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/transport/s3client"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestCaptureRejectsOversizedObject(t *testing.T) {
	c := s3test.New(func(r *http.Request) *http.Response {
		if r.URL.Query().Has("list-type") {
			return s3test.Response(200, "<ListBucketResult><Contents><Key>p/huge</Key></Contents></ListBucketResult>")
		}
		if r.Method != "HEAD" {
			t.Fatal("oversized object downloaded")
		}
		res := s3test.Response(200, "")
		res.ContentLength = s3client.MaxObjectSize + 1
		res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
		res.Header.Set("ETag", "version")
		return res
	})
	if err := Capture(t.Context(), c, nil); err == nil || !strings.Contains(err.Error(), "multipart restore limit") {
		t.Fatal(err)
	}
}
