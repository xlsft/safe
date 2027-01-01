package engine

import (
	"errors"
	"os"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestCheckpointAdmitsOnlyProvenBackfill(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	var snapshots []repo.Snapshot
	for range 4 {
		s, err := f.Run(ctx, "web")
		must(t, err)
		snapshots = append(snapshots, s)
	}
	for _, start := range []int{0, 1} {
		c := f.App.Config()
		c.Runtime.State = t.TempDir()
		other, err := Open(ctx, c, Options{})
		must(t, err)
		recoverA := removeReceipt(t, r, snapshots[start], "commits")
		recoverB := removeReceipt(t, r, snapshots[start+1], "commits")
		must(t, other.Verify(ctx, "archive", true))
		recoverA()
		recoverB()
		// A larger inventory can still be missing a pinned row. Its
		// latest ID and timestamp are unchanged in this substitution.
		recoverKnown := removeReceipt(t, r, snapshots[2-start*2], "commits")
		if err := other.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
			t.Fatal("accepted substitution", err)
		}
		recoverKnown()
		must(t, other.Verify(ctx, "archive", true))
		must(t, other.Close())
		other, err = Open(ctx, c, Options{})
		must(t, err)
		must(t, other.Verify(ctx, "archive", true))
		recoverA = removeReceipt(t, r, snapshots[start], "commits")
		if _, err := other.Run(ctx, "web"); !errors.Is(err, repo.ErrCorrupt) {
			t.Fatal("backfill was not pinned", err)
		}
		recoverA()
		_, err = other.Run(ctx, "web")
		must(t, err)
		must(t, other.Close())
	}
}

func TestBackfilledRejectionPreservesLaterDecision(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	var first repo.Snapshot
	for i := range 2 {
		s, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Review(ctx, "web", s.ID, false))
		if i == 0 {
			first = s
		}
	}
	c := f.App.Config()
	c.Runtime.State = t.TempDir()
	restore := removeReceipt(t, r, first, "holds")
	_, _, _, err = checkedHistory(ctx, c, r, "web")
	must(t, err)
	restore()
	_, _, _, err = checkedHistory(ctx, c, r, "web")
	must(t, err)
	removeReceipt(t, r, first, "rejected")
	if _, _, _, err := checkedHistory(ctx, c, r, "web"); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatal("lost earlier rejection", err)
	}
}
