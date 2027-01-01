package engine

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestApprovalPinsCommitBeforeStaleList(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, e := f.Run(ctx, "web")
	must(t, e)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new-value"), 0600))
	_, e = f.Run(ctx, "web")
	must(t, e)
	must(t, f.Verify(ctx, "archive", true))
	prune := func() error {
		_, e := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		return e
	}
	must(t, prune())
	c := f.Config()
	src := c.Sources["web"]
	src.Guard.MinSize = "4B"
	c.Sources["web"] = src
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("abc"), 0600))
	held, e := f.Run(ctx, "web")
	if !errors.Is(e, ErrHeld) {
		t.Fatal(e)
	}
	r, e := f.repository(ctx, c, "archive", nil)
	must(t, e)
	var all, commits []string
	must(t, r.Storage.Walk(ctx, "v1/", func(k string, ts time.Time) error {
		if strings.Contains(k, "/retired/") {
			ts = ts.Add(-25 * time.Hour)
		}
		entry := fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>", k, ts.UTC().Format(time.RFC3339))
		all = append(all, entry)
		if strings.Contains(k, "/commits/") {
			commits = append(commits, entry)
		}
		return nil
	}))
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := req.URL.Query().Get("prefix")
		entries := commits
		if p == "backup/v1/" {
			entries = all
		} else if !strings.HasPrefix(p, "backup/v1/shared/commits/") {
			return
		}
		w.WriteHeader(200)
		fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>%s</ListBucketResult>", len(entries), strings.Join(entries, ""))
	})
	f.fault.Store(&h)
	must(t, f.Review(ctx, "web", held.ID, true))
	must(t, f.Restore(ctx, "archive", "web@"+held.ID, f.dir+"/before"))
	// The last successful verification covers precisely the stale listing.
	if err := prune(); !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("prune accepted stale list: %v", err)
	}
	if err := f.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("verify accepted stale list: %v", err)
	}
	// Even without prior state a hidden approval must not be counted as an absent hold.
	fresh := *c
	fresh.Runtime.State = t.TempDir()
	if _, _, _, err := checkedHistory(ctx, &fresh, r, "web"); !errors.Is(err, repo.ErrCorrupt) {
		t.Error("unlisted approval on first import", err)
	}
	f.fault.Store(nil)
	restore := removeReceipt(t, r, held, "commits")
	if err := f.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
		t.Error("approval was not pinned", err)
	}
	restore()
	must(t, f.Verify(ctx, "archive", true))
	must(t, prune())
	must(t, f.Restore(ctx, "archive", "web@"+held.ID, f.dir+"/after"))
}
