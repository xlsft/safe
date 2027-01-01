package engine

import (
	"errors"
	"os"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestCommitRecoveredRejectionMarker(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	var holds []repo.Snapshot
	for range 4 {
		s, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Review(ctx, "web", s.ID, false))
		holds = append(holds, s)
	}
	for _, tc := range []struct {
		name               string
		start, end, pinned int
	}{
		{"first", 0, 1, 1},
		{"middle pair", 1, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := f.App.Config()
			c.Runtime.State = t.TempDir()
			var restore []func()
			for _, s := range holds[tc.start:tc.end] {
				restore = append(restore, removeReceipt(t, r, s, "rejected"))
			}
			app, err := Open(ctx, c, Options{})
			must(t, err)
			defer app.Close()
			must(t, app.Verify(ctx, "archive", true))
			for _, recoverMarker := range restore {
				recoverMarker()
			}
			// The original latest decision survives both substitutions.
			recoverPinned := removeReceipt(t, r, holds[tc.pinned], "rejected")
			if err := app.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
				t.Fatal("accepted a replacement for a pinned rejection", err)
			}
			recoverPinned()
			must(t, app.Verify(ctx, "archive", true))
			recoverAdded := removeReceipt(t, r, holds[tc.start], "rejected")
			if _, err := app.Run(ctx, "web"); !errors.Is(err, repo.ErrCorrupt) {
				t.Fatal("did not pin the recovered rejection", err)
			}
			recoverAdded()
			got, err := app.Run(ctx, "web")
			if !errors.Is(err, ErrHeld) || got.ID == holds[tc.start].ID {
				t.Fatal("did not capture a new candidate", got, err)
			}
			must(t, app.Review(ctx, "web", got.ID, false))
		})
	}
}
