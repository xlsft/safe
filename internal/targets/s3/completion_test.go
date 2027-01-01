package s3

import (
	"bytes"
	"net/http"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestRestoreRequiresMultipartCompletion(t *testing.T) {
	entry := repo.Entry{Kind: "object", Path: []byte("file"), Size: 8<<20 + 1}
	payload := make([]byte, entry.Size)
	for _, tc := range []struct{ name, response string }{
		{"empty", ""},
		{"proxy", "<html><body>Proxy error</body></html>"},
		{"embedded error", "<Error><Code>InvalidPart</Code></Error>"},
		{"blank ETag", "<CompleteMultipartUploadResult><ETag> </ETag></CompleteMultipartUploadResult>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var parts, completions, aborts int
			c := stub(func(r *http.Request) *http.Response {
				switch {
				case r.URL.Query().Has("uploads"):
					return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
				case r.Method == "PUT":
					parts++
					res := s3test.Response(200, "")
					res.Header.Set("ETag", "part")
					return res
				case r.Method == "POST":
					completions++
					return s3test.Response(200, tc.response)
				case r.Method == "DELETE" && r.URL.Query().Get("uploadId") == "id":
					aborts++
					return s3test.Response(204, "")
				default:
					t.Fatal("unexpected request", r.Method, r.URL)
					return nil
				}
			})
			err := c.Restore(t.Context(), entry, bytes.NewReader(payload), "")
			if err == nil || parts != 2 || completions != 1 || aborts != 1 {
				t.Fatalf("parts=%d completions=%d aborts=%d error=%v", parts, completions, aborts, err)
			}
		})
	}
}
