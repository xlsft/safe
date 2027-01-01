package bucket

import (
	"net/http"
	"testing"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestProbeListingPage(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"empty response", "", false},
		{"proxy error", "<html><body>Proxy error</body></html>", false},
		{"missing result", "<ListBucketResult/>", false},
		{"missing key", "<ListBucketResult><KeyCount>1</KeyCount></ListBucketResult>", false},
		{"missing token", "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>", false},
		{"empty bucket", "<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>", true},
		{"zero keys", "<ListBucketResult><KeyCount>0</KeyCount></ListBucketResult>", true},
		{"raw key", "<ListBucketResult><Contents><Key>p/a%</Key></Contents></ListBucketResult>", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				calls++
				q := r.URL.Query()
				if !q.Has("list-type") || q.Get("max-keys") != "1" || calls > 1 {
					t.Fatal("unexpected probe request", calls, q)
				}
				return s3test.Response(200, tc.body)
			})
			if err := Probe(t.Context(), c); (err == nil) != tc.valid || calls != 1 {
				t.Fatalf("calls=%d error=%v", calls, err)
			}
		})
	}
}
