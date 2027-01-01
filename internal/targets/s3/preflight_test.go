package s3

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestRestoreChecksAllKeysBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, destination, last, fail string
		want                          []string
	}{
		{"marker at root", "", "app/", "non-empty destination prefix", nil},
		{"marker under prefix", "new/", "app/", "", []string{"/fixture/new/a", "/fixture/new/"}},
		{"root", "", "app/b", "", []string{"/fixture/a", "/fixture/b"}},
		{"duplicate in old snapshot", "new/", "app/a", "duplicate", nil},
		{"longer prefix", "longer/", "app/" + strings.Repeat("a", 1020), "1024", nil},
		{"outside source", "new/", "other/key", repo.ErrCorrupt.Error(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, reads []string
			c := stub(func(r *http.Request) *http.Response {
				switch r.Method {
				case "PUT":
					writes = append(writes, r.URL.Path)
				case "GET":
					reads = append(reads, r.URL.Path)
				default:
					t.Fatal(r.Method)
				}
				return s3test.Response(200, "")
			})
			c.Config.Prefix = tc.destination
			err := c.RestoreSnapshot(t.Context(), "app/", func(visit func(repo.Entry, io.Reader) error) error {
				for _, path := range []string{"app/a", tc.last} {
					if err := visit(repo.Entry{Kind: "object", Path: []byte(path)}, strings.NewReader("")); err != nil {
						return err
					}
				}
				return nil
			})
			if !slices.Equal(writes, tc.want) || !slices.Equal(reads, tc.want) || (err == nil) != (tc.fail == "") || err != nil && !strings.Contains(err.Error(), tc.fail) {
				t.Fatal(writes, reads, err)
			}
		})
	}
}
