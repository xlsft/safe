package s3client_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestWalkContinuationEcho(t *testing.T) {
	const first = "<Contents><Key>p/a</Key></Contents><IsTruncated>true</IsTruncated>" +
		"<NextContinuationToken>+%2F</NextContinuationToken>"
	const last = "<Contents><Key>p%2Fc</Key></Contents><IsTruncated>false</IsTruncated>"
	echo := func(token string) string { return "<ContinuationToken>" + token + "</ContinuationToken>" }
	for _, tc := range []struct {
		name  string
		pages []string
		valid bool
		want  []string
	}{
		{"unexpected first token", []string{echo("other") + first}, false, nil},
		{"wrong token", []string{first, echo("other") + last}, false, []string{"a"}},
		{"empty token", []string{first, "<ContinuationToken/>" + last}, false, []string{"a"}},
		{"decoded token", []string{first, echo("+/") + last}, false, []string{"a"}},
		{"opaque token", []string{first, echo("+%2F") + last}, true, []string{"a", "c"}},
		{"omitted token", []string{first, last}, true, []string{"a", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				q := r.URL.Query()
				if pages >= len(tc.pages) || pages > 0 && q.Get("continuation-token") != "+%2F" {
					t.Fatal("unexpected page request", pages, q)
				}
				body := tc.pages[pages]
				pages++
				return s3test.Response(200, "<ListBucketResult><EncodingType>url</EncodingType>"+
					body+"</ListBucketResult>")
			})
			var got []string
			err := c.Walk(t.Context(), "", func(k string, _ time.Time) error {
				got = append(got, k)
				return nil
			})
			if (err == nil) != tc.valid || !slices.Equal(got, tc.want) || pages != len(tc.pages) {
				t.Fatalf("pages=%d keys=%q error=%v", pages, got, err)
			}
		})
	}
}
