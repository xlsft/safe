package engine

import (
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestReviewRetryAfterLateSuccess(t *testing.T) {
	for _, kind := range []string{"commits", "rejected"} {
		t.Run(kind, func(t *testing.T) {
			approve := kind == "commits"
			f := newArchive(t)
			ctx := t.Context()
			must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
			held, err := f.Run(ctx, "web")
			if !errors.Is(err, ErrHeld) {
				t.Fatal(err)
			}
			child, release := delayPublication(t, f, kind)
			err = f.Review(child, "web", held.ID, approve)
			release()
			if !errors.Is(err, ErrUnconfirmed) {
				t.Fatal(err)
			}

			observe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					t.Errorf("retry attempted PUT %s", r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
				}
			})
			f.fault.Store(&observe)
			// The first retry must reconcile the journal. Later retries have
			// only the repository's original hold and decision to rely on.
			for range 2 {
				restartPublication(t, f)
				must(t, f.Review(ctx, "web", held.ID, approve))
				reject(t, f.Review(ctx, "web", held.ID, !approve))
				result, outcome := f.Probe(ctx, "web", held.Run)
				if result.ID != held.ID || approve && outcome != nil || !approve && !errors.Is(outcome, repo.ErrRejected) {
					t.Fatal(result, outcome)
				}
				if approve {
					data, err := os.ReadFile(manualPath(f.Config(), "web"))
					must(t, err)
					want := result.Completed.Format(time.RFC3339Nano) + "\n" + held.Completed.Format(time.RFC3339Nano)
					if string(data) != want {
						t.Fatalf("manual approval %q, want %q", data, want)
					}
				}
			}
		})
	}
}

func TestReviewRetryRequiresOriginalHold(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	ordinary, err := f.Run(ctx, "web")
	must(t, err)
	for _, approve := range []bool{true, false} {
		reject(t, f.Review(ctx, "web", ordinary.ID, approve))
	}
}

func TestReviewRetryPreservesNewerManualRun(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	must(t, f.Review(ctx, "web", held.ID, true))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new"), 0600))
	latest, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Review(ctx, "web", held.ID, true))
	data, err := os.ReadFile(manualPath(f.Config(), "web"))
	must(t, err)
	if string(data) != latest.Completed.Format(time.RFC3339Nano) {
		t.Fatalf("manual checkpoint changed to %q", data)
	}
	checkSuccessGauges(t, f.App, latest)
}
