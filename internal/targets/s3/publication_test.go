package s3

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestCommitRefusedRetry(t *testing.T) {
	var attempts atomic.Int32
	c := uploadRetryStore(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(504)
		} else {
			w.WriteHeader(403)
		}
	})
	if err := c.Create(t.Context(), "v1/shared/commits/fixture/run", []byte("data")); !errors.Is(err, repo.ErrUnconfirmed) || attempts.Load() != 2 {
		t.Fatal(err)
	}
}
