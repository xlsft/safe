package engine

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
)

func TestGCRenameInFlight(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	first, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("second"), 0600))
	second, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", false))
	original := f.App.Config()
	must(t, f.Close())
	renamed := f.plan(t, func(p string) string { return strings.ReplaceAll(p, "archive", "renamed") })
	f.App, err = Open(ctx, renamed, Options{})
	must(t, err)
	must(t, f.Verify(ctx, "renamed", true))
	key := config.Secret{File: f.dir + "/maintenance"}
	expired, err := f.Prune(ctx, "renamed", key, true)
	must(t, err)
	if len(expired) != 1 || expired[0].ID != first.ID {
		t.Fatalf("unexpected retirement: %v", expired)
	}
	r, err := f.repository(ctx, renamed, "renamed", nil)
	must(t, err)
	// Complete delayed collection without waiting for the 24-hour grace period.
	live := []repository.Snapshot{second}
	must(t, r.Collect(ctx, live, 0))
	if err = r.Check(ctx, first, 0, 1); !errors.Is(err, repository.ErrMissing) {
		t.Fatalf("expected the retired block to be gone, got %v", err)
	}
	must(t, r.CheckMany(ctx, live, 0, 1))
	must(t, f.Close())
	f.App, err = Open(ctx, original, Options{})
	must(t, err)
	must(t, f.Verify(ctx, "archive", false))
	// Restart at partition zero. The previous check covered a different inventory.
	_, err = f.Prune(ctx, "archive", key, true)
	reject(t, err)
	must(t, f.Verify(ctx, "archive", false))
	_, err = f.Prune(ctx, "archive", key, true)
	must(t, err)
}

func TestGCResumeWithUnrelatedRetirement(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	for range 2 {
		_, err := f.Run(ctx, "web")
		must(t, err)
	}
	key := config.Secret{File: f.dir + "/maintenance"}
	must(t, f.Verify(ctx, "archive", true))
	_, err := f.Prune(ctx, "archive", key, true)
	must(t, err)
	must(t, f.Verify(ctx, "archive", false))
	path := c.Runtime.State + "/verify-archive.json"
	frozen, _, err := readCursor(c, path, false)
	must(t, err)
	_, err = f.Run(ctx, "web")
	must(t, err)
	// A new commit changes the live inventory, but the earlier retirement
	// has no bearing on this frozen cycle.
	must(t, f.Verify(ctx, "archive", false))
	done, _, err := readCursor(c, path, false)
	must(t, err)
	if done.Cursor != 0 || done.Inventory != frozen.Inventory {
		t.Fatal("unrelated retirement restarted the cycle")
	}
	_, err = f.Prune(ctx, "archive", key, true)
	reject(t, err)

	// A paged cursor with a missing page must still fail closed when
	// checking whether a retirement affects it.
	frozen.Rows = nil
	frozen.Generation = repository.Nonce()
	frozen.Pages = []string{strings.Repeat("a", 64)}
	must(t, frozen.save(c, path))
	if err = f.Verify(ctx, "archive", false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing verification page: %v", err)
	}
	must(t, f.Verify(ctx, "archive", true))
}
