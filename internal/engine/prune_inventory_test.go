package engine

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
)

func TestPruneRejectsIncompleteSecondInventory(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, err := f.Run(ctx, "web")
	must(t, err)
	live, err := f.Run(ctx, "web") // shares the first snapshot's block
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))
	prune := func() error {
		_, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		return err
	}
	must(t, prune())

	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	var entries []string
	must(t, r.Storage.Walk(ctx, "v1/", func(k string, ts time.Time) error {
		if strings.Contains(k, "/retired/") {
			ts = ts.Add(-25 * time.Hour)
		}
		entries = append(entries, fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>", k, ts.UTC().Format(time.RFC3339)))
		return nil
	}))

	// A syntactically complete second LIST can still omit the live commit.
	var visits, deletes atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodDelete {
			deletes.Add(1)
		}
		switch req.URL.Query().Get("prefix") {
		case "backup/v1/shared/commits/":
			if visits.Add(1) == 2 {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, "<ListBucketResult><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>")
			}
		case "backup/v1/":
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>%s</ListBucketResult>", len(entries), strings.Join(entries, ""))
		}
	})
	f.fault.Store(&h)
	err = prune()
	f.fault.Store(nil)
	if visits.Load() != 2 || !errors.Is(err, repository.ErrInventoryChanged) || deletes.Load() != 0 {
		t.Fatalf("commit lists=%d, prune=%v, deletes=%d", visits.Load(), err, deletes.Load())
	}
	must(t, r.Check(ctx, live, 0, 1))
	reject(t, prune())
	must(t, f.Verify(ctx, "archive", true))
	must(t, prune())
}
