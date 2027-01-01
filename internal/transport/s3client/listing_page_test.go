package s3client_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestWalkRequiresListingPage(t *testing.T) {
	const first = "<ListBucketResult><Contents><Key>p/a</Key></Contents>" +
		"<IsTruncated>true</IsTruncated><NextContinuationToken>B</NextContinuationToken></ListBucketResult>"
	for _, tc := range []struct {
		name, last string
		valid      bool
	}{
		{"empty response", "", false},
		{"proxy error", "<html><body>Proxy error</body></html>", false},
		{"embedded error", "<Error><Code>InternalError</Code></Error>", false},
		{"missing result", "<ListBucketResult/>", false},
		{"empty final page", "<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>", true},
		{"zero keys", "<ListBucketResult><KeyCount>0</KeyCount></ListBucketResult>", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				pages++
				if pages == 1 {
					return s3test.Response(200, first)
				}
				if pages != 2 || r.URL.Query().Get("continuation-token") != "B" {
					t.Fatal("unexpected page request", pages)
				}
				return s3test.Response(200, tc.last)
			})
			var got []string
			err := c.Walk(t.Context(), "", func(key string, _ time.Time) error {
				got = append(got, key)
				return nil
			})
			if (err == nil) != tc.valid || pages != 2 || !slices.Equal(got, []string{"a"}) {
				t.Fatalf("pages=%d keys=%q error=%v", pages, got, err)
			}
		})
	}
}
