package engine

import (
	"errors"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestPrunePreviewChecksHistoryWithoutSaving(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	first, err := f.Run(ctx, "web")
	must(t, err)
	last, err := f.Run(ctx, "web")
	must(t, err)
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	restore := removeReceipt(t, r, last, "commits")
	rows, err := f.Prune(ctx, "archive", config.Secret{}, false)
	if len(rows) != 0 || !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("planned from an incomplete inventory: %v", err)
	}
	restore()
	c := f.App.Config()
	c.Runtime.State = f.dir + "/preview"
	fresh, err := Open(ctx, c, Options{})
	must(t, err)
	defer fresh.Close()
	rows, err = fresh.Prune(ctx, "archive", config.Secret{}, false)
	must(t, err)
	if len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("unexpected preview: %v", rows)
	}
	if _, err := os.Lstat(c.Runtime.State + "/.safe-verify"); !os.IsNotExist(err) {
		t.Errorf("preview initialized verification state: %v", err)
	}
}
