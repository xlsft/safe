package bucket

import (
	"io"
	"net/http"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/targets/s3"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func captureWithHeaders(t *testing.T, headers http.Header, add func(repo.Entry, io.Reader) error) error {
	t.Helper()
	c := s3test.New(func(r *http.Request) *http.Response {
		if r.URL.Query().Has("list-type") {
			return s3test.Response(200, "<ListBucketResult><Contents><Key>p/a</Key></Contents></ListBucketResult>")
		}
		res := s3test.Response(200, "abc")
		res.Header.Set("ETag", "pinned")
		if r.Method == "GET" {
			for name, values := range headers {
				for _, value := range values {
					res.Header.Add(name, value)
				}
			}
		}
		return res
	})
	return Capture(t.Context(), c, add)
}

func TestCaptureRepeatedHeaders(t *testing.T) {
	headers := http.Header{
		"Cache-Control":    {"public", "max-age=60"},
		"Content-Language": {"en", "de"},
		"Content-Encoding": {"gzip", "br"},
		"X-Amz-Meta-Color": {"red", "green"},
		"X-Amz-Meta-Text":  {"a,b"},
	}
	var put http.Header
	dst := &s3.Store{Client: s3test.New(func(r *http.Request) *http.Response {
		if r.Method == "PUT" {
			put = r.Header.Clone()
		}
		return s3test.Response(200, "abc")
	})}
	err := captureWithHeaders(t, headers, func(v repo.Entry, r io.Reader) error {
		return dst.Restore(t.Context(), v, r, "p/")
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range headers {
		if got, want := put.Get(name), strings.Join(values, ", "); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestCaptureRepeatedSingleton(t *testing.T) {
	for _, name := range []string{"Content-Type", "Content-Disposition", "Expires", "X-Amz-Website-Redirect-Location"} {
		t.Run(name, func(t *testing.T) {
			err := captureWithHeaders(t, http.Header{name: {"a", "b"}}, func(repo.Entry, io.Reader) error {
				t.Fatal("accepted ambiguous headers")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatal(err)
			}
		})
	}
}
