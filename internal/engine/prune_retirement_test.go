package engine

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
)

func TestPruneRejectsUnlistedRetirement(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	old, err := f.Run(ctx, "web")
	must(t, err)
	young, err := f.Run(ctx, "web")
	must(t, err)
	prune := func() error {
		_, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		return err
	}
	must(t, f.Verify(ctx, "archive", true))
	must(t, prune())
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new payload"), 0600))
	live, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))

	// Replay a successful listing from just before the second retirement.
	// Both retired snapshots share a block no longer used by the survivor.
	var entries, incomplete, commits []string
	must(t, r.Storage.Walk(ctx, "v1/", func(k string, ts time.Time) error {
		if strings.Contains(k, "/retired/") && strings.HasSuffix(k, "/"+old.Run) {
			ts = ts.Add(-25 * time.Hour)
		}
		entry := fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>", k, ts.UTC().Format(time.RFC3339))
		entries = append(entries, entry)
		if strings.HasSuffix(k, "/"+young.Run) {
			return nil
		}
		incomplete = append(incomplete, entry)
		if strings.Contains(k, "/commits/") {
			commits = append(commits, entry)
		}
		return nil
	}))
	for _, hideCommit := range []bool{false, true} {
		var deletes, lists atomic.Int32
		h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodDelete {
				deletes.Add(1)
			}
			rows := entries
			switch req.URL.Query().Get("prefix") {
			case "backup/v1/shared/commits/":
				// On retry the final commit list also omits the young snapshot.
				if lists.Add(1) != 2 || !hideCommit {
					return
				}
				rows = commits
			case "backup/v1/":
				if hideCommit {
					rows = incomplete
				}
			default:
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>%s</ListBucketResult>", len(rows), strings.Join(rows, ""))
		})
		f.fault.Store(&h)
		err = prune()
		f.fault.Store(nil)
		if lists.Load() != 2 || !errors.Is(err, repository.ErrInventoryChanged) || deletes.Load() != 0 {
			t.Errorf("hide commit=%v, lists=%d, prune=%v, deletes=%d", hideCommit, lists.Load(), err, deletes.Load())
		}
		must(t, r.CheckMany(ctx, []repository.Snapshot{live, young, old}, 0, 1))
		reject(t, prune())
		must(t, f.Verify(ctx, "archive", true))
	}
	must(t, prune())
}
