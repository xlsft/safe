package s3

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestRestoreChargesRetriedUploads(t *testing.T) {
	for _, size := range []int64{3, 8<<20 + 1} {
		var sent, charged atomic.Int64
		c := uploadRetryStore(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
			case http.MethodPut:
				n, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					t.Error(err)
				}
				sent.Add(n)
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, "<Error><Code>ServiceUnavailable</Code></Error>")
			case http.MethodDelete:
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Errorf("unexpected %s", r.Method)
			}
		})
		c.Wait = func(_ context.Context, n int) error {
			charged.Add(int64(n))
			return nil
		}
		entry := repo.Entry{Kind: "object", Path: []byte("k"), Size: size}
		err := c.Restore(t.Context(), entry, bytes.NewReader(make([]byte, size)), "")
		want := 2 * min(size, 8<<20)
		if err == nil || sent.Load() != want || charged.Load() != want {
			t.Errorf("size %d: sent %d, charged %d, want %d, error %v", size, sent.Load(), charged.Load(), want, err)
		}
	}
}
