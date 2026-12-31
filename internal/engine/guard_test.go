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

func TestGuardCountsHardlinkPaths(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	src := c.Sources["web"]
	src.Guard.MinSize = "10B"
	c.Sources["web"] = src
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("123456"), 0600))
	must(t, os.Link(f.dir+"/tree/item", f.dir+"/tree/link"))
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))
	_, snap, err := f.Lookup(ctx, "archive", "web@latest")
	must(t, err)
	if snap.Bytes != 6 || snap.LogicalBytes != 12 {
		t.Fatalf("unexpected byte counts: %+v", snap)
	}
	out := t.TempDir() + "/restored"
	must(t, f.Restore(ctx, "archive", "web@latest", out))
	file, err := os.Stat(out + "/item")
	must(t, err)
	link, err := os.Stat(out + "/link")
	must(t, err)
	if !os.SameFile(file, link) || link.Size() != 6 {
		t.Fatal("hardlink lost on restore")
	}
}
