package s3

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestRestoreHeaderBytes(t *testing.T) {
	for name, filename := range map[string]string{
		"latin1": "caf\xe9.txt",
		"utf8":   "café.txt",
		"mixed":  "café\xff.txt",
	} {
		t.Run(name, func(t *testing.T) {
			disposition := "attachment; filename=\"" + filename + "\""
			b, err := json.Marshal(repo.Entry{
				Kind: "object", Path: []byte("p/a"), Size: 3,
				Headers:  map[string]string{"disposition": disposition},
				Metadata: map[string]string{"name": filename, "empty": ""},
			})
			if err != nil {
				t.Fatal(err)
			}
			var restored repo.Entry
			if err := json.Unmarshal(b, &restored); err != nil {
				t.Fatal(err)
			}
			var put http.Header
			dst := stub(func(r *http.Request) *http.Response {
				if r.Method == "PUT" {
					put = r.Header.Clone()
				}
				return s3test.Response(200, "abc")
			})
			if err := dst.Restore(t.Context(), restored, strings.NewReader("abc"), "p/"); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"Content-Disposition": disposition, "X-Amz-Meta-Name": filename, "X-Amz-Meta-Empty": "",
			} {
				if got := put.Values(key); len(got) != 1 || got[0] != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}
