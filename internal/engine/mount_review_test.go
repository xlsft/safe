package engine

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestApprovalChecksCurrentRequiredMounts(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) {
		t.Fatalf("expected hold, got %v", err)
	}
	next := f.plan(t, func(s string) string {
		return strings.Replace(s, "local: true", "local: true, mounts: [/vol]", 1)
	})
	must(t, f.Reload(ctx, next))
	err = f.Review(ctx, "web", held.ID, true)
	if err == nil || !strings.Contains(err.Error(), "missing required mount") {
		t.Fatalf("approval after adding required volume: %v", err)
	}
	must(t, f.Review(ctx, "web", held.ID, false))
}
