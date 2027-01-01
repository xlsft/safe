package s3client_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestWalkListingEncoding(t *testing.T) {
	const encoded = "<EncodingType>url</EncodingType>"
	const key = "<Contents><Key>p/a</Key></Contents>"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"raw response", "<Contents><Key>p/a%2F+%</Key></Contents>", "a%2F+%"},
		{"unknown encoding", "<EncodingType>other</EncodingType>" + key, ""},
		{"bad escape", encoded + key + "<Contents><Key>p/b%</Key></Contents>", ""},
		{"duplicate", encoded + key + "<Contents><Key>p/%61</Key></Contents>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := s3test.New(func(r *http.Request) *http.Response {
				return s3test.Response(200, "<ListBucketResult>"+tc.body+"</ListBucketResult>")
			})
			var got string
			err := c.Walk(t.Context(), "", func(k string, _ time.Time) error {
				got += k
				return nil
			})
			if (err == nil) != (tc.want != "") || got != tc.want {
				t.Fatalf("keys=%q error=%v", got, err)
			}
		})
	}
}
