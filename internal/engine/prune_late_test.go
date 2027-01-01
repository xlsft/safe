package engine

import (
	"context"

	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestLateDeleteCannotDamageNewReceipt(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("replacement"), 0600))
	_, err = f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))
	secret := config.Secret{File: f.dir + "/maintenance"}
	_, err = f.Prune(ctx, "archive", secret, true)
	must(t, err)
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	var entries []string
	must(t, r.Storage.Walk(ctx, "v1/", func(k string, ts time.Time) error {
		// Advance the maintenance clock past the grace period.
		ts = ts.Add(-25 * time.Hour)
		entries = append(entries, fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>", k, ts.UTC().Format(time.RFC3339)))
		return nil
	}))
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	sent := make(chan *http.Request, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("prefix") == "backup/v1/" {
			w.WriteHeader(200)
			fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>%s</ListBucketResult>", len(entries), strings.Join(entries, ""))
		} else if req.Method == "DELETE" && strings.Contains(req.URL.Path, "/blocks/") {
			delayed := req.Clone(ctx)
			delayed.Body = http.NoBody
			sent <- delayed
			cancel()
			w.WriteHeader(504)
		}
	})
	f.fault.Store(&h)
	_, err = f.Prune(child, "archive", secret, true)
	if err == nil || len(sent) != 1 {
		t.Fatalf("wanted interrupted DELETE: %v", err)
	}
	f.fault.Store(nil)
	restartPublication(t, f)
	// This source uses the original bytes, shared by the store.
	_, err = f.Run(ctx, "files")
	if err == nil || !strings.Contains(err.Error(), "unconfirmed block deletion") {
		t.Fatalf("shared block reused: %v", err)
	}
	// Unrelated writes remain possible in the same repository.
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("third"), 0600))
	fresh, err := f.Run(ctx, "web")
	must(t, err)
	u, err := url.Parse(os.Getenv("SAFE_TEST_S3"))
	must(t, err)
	rec := httptest.NewRecorder()
	httputil.NewSingleHostReverseProxy(u).ServeHTTP(rec, <-sent)
	if rec.Code != 204 {
		t.Fatalf("delayed delete status: %d", rec.Code)
	}
	must(t, f.Verify(ctx, "archive", true))
	must(t, r.Check(ctx, fresh, 0, 1))
}
