package engine

import (
	"errors"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestEmptyTreeKeepsLastGoodSnapshot(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	src := c.Sources["web"]
	src.Guard.MinSize = ""
	c.Sources["web"] = src
	base, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.Remove(f.dir+"/tree/item"))
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) || held.Reason != "empty" || held.Baseline != base.ID {
		t.Fatalf("root-only snapshot should be held: %+v, %v", held, err)
	}
	must(t, f.Verify(ctx, "archive", true))
	plan, err := f.Prune(ctx, "archive", config.Secret{}, false)
	must(t, err)
	if len(plan) != 0 {
		t.Fatalf("retiring good snapshot: %v", plan)
	}
	for range 2 {
		_, err = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		reject(t, err)
	}
	out := t.TempDir() + "/restored"
	must(t, f.Restore(ctx, "archive", "web@latest", out))
	data, err := os.ReadFile(out + "/item")
	must(t, err)
	if string(data) != "abc" {
		t.Fatalf("restored %q", data)
	}
}
