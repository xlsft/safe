package engine

import (
	"errors"
	"os"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestRejectedHoldStaysRejected(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	for range 2 {
		held, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Review(ctx, "web", held.ID, false))
		restore := removeReceipt(t, r, held, "rejected")
		if err := f.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
			t.Error("verified missing rejection", err)
		}
		if err := f.Review(ctx, "web", held.ID, true); !errors.Is(err, repo.ErrCorrupt) {
			t.Fatal("approved rejected hold", err)
		}
		restore()
		must(t, f.Verify(ctx, "archive", true))
		if _, err := f.Probe(ctx, "web", held.Run); !errors.Is(err, repo.ErrRejected) {
			t.Fatal(err)
		}
	}
}
