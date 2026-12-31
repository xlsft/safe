package engine

import (
	"bytes"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestVerificationReadFailureSurvivesRestart(t *testing.T) {
	for _, fault := range []string{"hard link", "credential stat"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchive(t)
			ctx, c := t.Context(), f.Config()
			for range 2 {
				_, err := f.Run(ctx, "web")
				must(t, err)
			}
			must(t, f.Verify(ctx, "archive", true))
			path := c.Runtime.State + "/verify-archive.json"
			before, err := os.ReadFile(path)
			must(t, err)
			alias := f.dir + "/alias"
			if fault == "hard link" {
				must(t, os.Link(path, alias))
			} else {
				// A symlink loop fails Stat even when the test runs as root.
				must(t, os.Rename(f.dir+"/key", alias))
				must(t, os.Symlink("key", f.dir+"/key"))
			}
			reject(t, f.Verify(ctx, "archive", true))
			info, err := os.Stat(path)
			must(t, err)
			after, err := os.ReadFile(path)
			must(t, err)
			if info.Mode().Perm() != 0600 || !bytes.Equal(before, after) {
				t.Fatal("verification modified an unsafe cursor")
			}
			must(t, f.Close())
			if fault == "hard link" {
				must(t, os.Remove(alias))
			} else {
				must(t, os.Rename(alias, f.dir+"/key"))
			}
			f.App, err = Open(ctx, c, Options{})
			must(t, err)
			key := config.Secret{File: f.dir + "/maintenance"}
			for part := 0; part <= 2; part++ {
				if part != 0 {
					must(t, f.Verify(ctx, "archive", false))
				}
				if expired, err := f.Prune(ctx, "archive", key, true); err == nil || len(expired) != 0 {
					t.Fatalf("prune accepted stale verification after %d partial checks", part)
				}
			}
			must(t, f.Verify(ctx, "archive", true))
			expired, err := f.Prune(ctx, "archive", key, true)
			must(t, err)
			if len(expired) != 1 {
				t.Fatal("did not recover after full verification")
			}
		})
	}
}
