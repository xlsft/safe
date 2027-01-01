package engine

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestCommitLostBetweenReads(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	s, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("replacement"), 0600))

	// Lose the commit after the history scan, just before the direct GET.
	var reads atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "GET" && strings.Contains(req.URL.Path, "/commits/") && reads.Add(1) == 2 {
			_, key, ok := strings.Cut(req.URL.Path, "/backup/")
			if !ok {
				t.Error(req.URL.Path)
			} else if err := r.Storage.Delete(ctx, key); err != nil {
				t.Error(err)
			}
		}
	})
	f.fault.Store(&h)
	got, err := f.RunOccurrence(ctx, "web", s.Run)
	f.fault.Store(nil)
	if reads.Load() != 2 || !errors.Is(err, repo.ErrCorrupt) || got.ID != "" {
		t.Fatalf("replayed after loss of pinned receipt: reads=%d snapshot=%v err=%v", reads.Load(), got, err)
	}
	if _, err := r.Outcome(ctx, "web", s.Run); !errors.Is(err, repo.ErrMissing) {
		t.Fatal("published a replacement", err)
	}
	if err := f.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatal("lost checkpoint", err)
	}
}

func TestProbeLostDecisionBetweenReads(t *testing.T) {
	for _, kind := range []string{"commits", "rejected", "holds"} {
		t.Run(kind, func(t *testing.T) {
			f := newArchive(t)
			ctx := t.Context()
			must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
			s, err := f.Run(ctx, "web")
			if !errors.Is(err, ErrHeld) {
				t.Fatal(err)
			}
			if kind != "holds" {
				must(t, f.Review(ctx, "web", s.ID, kind == "commits"))
			}
			var reads atomic.Int32
			h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "GET" && strings.Contains(req.URL.Path, "/"+kind+"/") && reads.Add(1) == 2 {
					w.WriteHeader(http.StatusNotFound)
				}
			})
			f.fault.Store(&h)
			if _, err = f.Probe(ctx, "web", s.Run); !errors.Is(err, ErrUnconfirmed) {
				t.Error("confirmed inconsistent history", err)
			}
			f.fault.Store(nil)
			got, err := f.Probe(ctx, "web", s.Run)
			want := map[string]error{"commits": nil, "rejected": repo.ErrRejected, "holds": ErrHeld}
			if got.ID != s.ID || !errors.Is(err, want[kind]) {
				t.Fatal("failed to recover", got, err)
			}
		})
	}
}
