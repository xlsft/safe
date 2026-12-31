package s3client_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestWalkValidatesListing(t *testing.T) {
	const a = "<Contents><Key>p/a</Key></Contents>"
	const b = "<Contents><Key>p/b</Key></Contents>"
	const next = "<NextContinuationToken>next</NextContinuationToken>"
	const more = "<IsTruncated>true</IsTruncated>" + next
	const last = "<IsTruncated>false</IsTruncated>"
	for _, tc := range []struct {
		name  string
		pages []string
		want  []string
	}{
		{"short", []string{last + "<KeyCount>2</KeyCount>" + a}, nil},
		{"extra", []string{last + "<KeyCount>0</KeyCount>" + a}, nil},
		{"repeated", []string{last + "<KeyCount>2</KeyCount>" + a + a}, nil},
		{"across pages", []string{more + a, last + b + a}, nil},
		{"orphan token", []string{next + a}, nil},
		{"terminal token", []string{last + next + a}, nil},
		{"collapsed keys", []string{last + "<CommonPrefixes><Prefix>p/a/</Prefix></CommonPrefixes>"}, nil},
		{"missing key", []string{last + "<Contents/>"}, nil},
		{"unordered", []string{more + "<KeyCount>1</KeyCount>" + b, last + a}, []string{"b", "a"}},
		{"no count", []string{a + b}, []string{"a", "b"}},
		{"marker", []string{last + "<KeyCount>1</KeyCount><Contents><Key>p/</Key></Contents>"}, []string{""}},
		{"terminal empty token", []string{last + "<NextContinuationToken/>"}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				if page >= len(tc.pages) || page > 0 && r.URL.Query().Get("continuation-token") != "next" {
					t.Fatal("unexpected page request", page)
				}
				body := tc.pages[page]
				page++
				return s3test.Response(200, "<ListBucketResult>"+body+"</ListBucketResult>")
			})
			var got []string
			err := c.Walk(t.Context(), "", func(k string, _ time.Time) error {
				got = append(got, k)
				return nil
			})
			if (err == nil) != (tc.want != nil) || err == nil && !slices.Equal(got, tc.want) {
				t.Fatal(got, err)
			}
		})
	}
}
