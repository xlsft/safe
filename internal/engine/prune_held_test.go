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
)

func TestPruneStaleHoldAfterVerification(t *testing.T) {
	for _, mode := range []string{"control", "single-omission", "stale-list", "stale-all"} {
		t.Run(mode, func(t *testing.T) {
			f := newArchive(t)
			ctx := t.Context()
			r, err := f.repository(ctx, f.Config(), "archive", nil)
			must(t, err)
			old, err := f.Run(ctx, "web")
			must(t, err)
			must(t, os.WriteFile(f.dir+"/tree/item", []byte("new payload"), 0600))
			current, err := f.Run(ctx, "web")
			must(t, err)
			must(t, f.Verify(ctx, "archive", true))
			prune := func() error {
				_, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
				return err
			}
			if mode != "single-omission" {
				must(t, prune())
			}

			// The new hold reuses the old snapshot's only block.
			next := f.plan(t, func(s string) string {
				return strings.Replace(s, "min_size: 3B", "min_size: 4B", 1)
			})
			must(t, f.Reload(ctx, next))
			must(t, os.WriteFile(f.dir+"/tree/item", []byte("abc"), 0600))
			held, err := f.Run(ctx, "web")
			if !errors.Is(err, ErrHeld) {
				t.Fatal(err)
			}
			must(t, r.Check(ctx, held, 0, 1))

			var entries []string
			must(t, r.Storage.Walk(ctx, "v1/", func(k string, ts time.Time) error {
				if mode == "stale-all" && strings.Contains(k, "/holds/") {
					return nil
				}
				if strings.Contains(k, "/retired/") {
					ts = ts.Add(-25 * time.Hour)
				}
				entries = append(entries, fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>", k, ts.UTC().Format(time.RFC3339)))
				return nil
			}))
			var lists, mutations atomic.Int32
			h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodDelete || req.Method == http.MethodPut {
					mutations.Add(1)
				}
				switch req.URL.Query().Get("prefix") {
				case "backup/v1/shared/holds/":
					n := lists.Add(1)
					if n == 1 || mode == "control" || mode == "single-omission" && n != 2 {
						return
					}
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, "<ListBucketResult><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>")
				case "backup/v1/":
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>%s</ListBucketResult>", len(entries), strings.Join(entries, ""))
				}
			})
			f.fault.Store(&h)
			err = prune()
			f.fault.Store(nil)
			if err == nil || lists.Load() != 1 || mutations.Load() != 0 {
				t.Errorf("prune=%v, hold lists=%d, writes=%d", err, lists.Load(), mutations.Load())
			}
			if mode == "single-omission" {
				_, err := r.ResolveID(ctx, "web", old.ID)
				must(t, err)
			}
			must(t, r.Check(ctx, current, 0, 1))
			must(t, r.Check(ctx, held, 0, 1))
			must(t, f.Verify(ctx, "archive", true))
			must(t, f.Review(ctx, "web", held.ID, true))
		})
	}
}
