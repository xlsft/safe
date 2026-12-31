package s3

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

type largeObject struct {
	io.Reader
	size int64
	err  error
}

func (r *largeObject) NextPart(n int64) (io.ReadSeeker, error) {
	r.size = n
	if r.err != nil {
		return nil, r.err
	}
	return bytes.NewReader(make([]byte, n)), nil
}

func TestRestoreAdaptiveMultipart(t *testing.T) {
	const boundary int64 = 83886080000
	for _, n := range []int64{boundary, boundary + 1, boundary + 2} {
		var partSize int64
		c := stub(func(r *http.Request) *http.Response {
			if r.URL.Query().Has("uploads") {
				return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>large</UploadId></InitiateMultipartUploadResult>")
			}
			if r.Method == "DELETE" {
				return s3test.Response(204, "")
			}
			if r.URL.Query().Get("partNumber") != "1" {
				t.Fatal("unexpected request", r.URL)
			}
			var err error
			partSize, err = io.Copy(io.Discard, r.Body)
			if err != nil {
				t.Fatal(err)
			}
			return s3test.Response(403, "<Error><Code>PartDenied</Code></Error>")
		})
		var src io.Reader = &largeObject{Reader: bytes.NewReader(make([]byte, 8<<20))}
		if n == boundary+2 {
			src = bytes.NewReader(make([]byte, 16<<20))
		}
		err := c.Restore(t.Context(), repo.Entry{Kind: "object", Path: []byte("app/large"), Size: n}, src, "app/")
		if err == nil || partSize == 0 || (n+partSize-1)/partSize > 10000 || n == boundary+1 && src.(*largeObject).size != partSize {
			t.Fatalf("size %d first part %d error %v", n, partSize, err)
		}
	}
}

func TestRestoreMultipartLimits(t *testing.T) {
	const max int64 = 10000 * (5 << 30)
	calls := 0
	c := stub(func(r *http.Request) *http.Response {
		calls++
		if r.Method == "DELETE" {
			return s3test.Response(204, "")
		}
		return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>large</UploadId></InitiateMultipartUploadResult>")
	})
	src := &largeObject{err: io.ErrUnexpectedEOF}
	v := repo.Entry{Kind: "object", Path: []byte("app/large"), Size: max + 1}
	if err := c.Restore(t.Context(), v, src, "app/"); err == nil || calls != 0 {
		t.Fatal(calls, err)
	}
	v.Size = max
	if err := c.Restore(t.Context(), v, src, "app/"); !errors.Is(err, io.ErrUnexpectedEOF) || calls != 2 || src.size != 5<<30 {
		t.Fatal(calls, src.size, err)
	}
	if err := c.Restore(t.Context(), v, io.LimitReader(src, 0), "app/"); err == nil || calls != 4 {
		t.Fatal(calls, err)
	}
}
