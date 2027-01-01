package bucket

import (
	"io"
	"net/http"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestBucketEncodedListing(t *testing.T) {
	const first = "<ListBucketResult><EncodingType>url</EncodingType>" +
		"<Contents><Key>p%2Fskip%2F%01</Key></Contents><IsTruncated>true</IsTruncated>" +
		"<NextContinuationToken>+%2F</NextContinuationToken></ListBucketResult>"
	const last = "<ListBucketResult><EncodingType>url</EncodingType>" +
		"<Contents><Key>p%2Fa%01%20+%2B%252F</Key></Contents><IsTruncated>false</IsTruncated></ListBucketResult>"
	const want = "p/a\x01 ++%2F"
	for _, mode := range []string{"probe", "capture"} {
		t.Run(mode, func(t *testing.T) {
			pages := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				q := r.URL.Query()
				if q.Has("list-type") {
					pages++
					if q.Get("encoding-type") != "url" || q.Get("prefix") != "p/" {
						t.Fatal("unexpected list parameters", q)
					}
					if mode == "probe" && (q.Get("max-keys") != "1" || pages != 1) {
						t.Fatal("probe should only request one key")
					}
					if pages == 1 {
						return s3test.Response(200, first)
					}
					if pages != 2 || q.Get("continuation-token") != "+%2F" {
						t.Fatal("unexpected continuation", q)
					}
					return s3test.Response(200, last)
				}
				if mode == "probe" || r.URL.Path != "/fixture/"+want {
					t.Fatalf("unexpected %s %q", r.Method, r.URL.Path)
				}
				res := s3test.Response(200, "abc")
				res.Header.Set("ETag", `"a"`)
				return res
			})
			c.Config.Exclude = []string{"skip/"}
			if mode == "probe" {
				if err := Probe(t.Context(), c); err != nil || pages != 1 {
					t.Fatalf("pages=%d error=%v", pages, err)
				}
				return
			}
			var got string
			err := Capture(t.Context(), c, func(e repo.Entry, r io.Reader) error {
				got += string(e.Path)
				_, err := io.Copy(io.Discard, r)
				return err
			})
			if err != nil || got != want || pages != 2 {
				t.Fatalf("pages=%d got=%q error=%v", pages, got, err)
			}
		})
	}
}
