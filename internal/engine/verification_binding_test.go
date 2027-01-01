package engine

import (
	"os"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestGCRenameFailureRevokesPrune(t *testing.T) {
	for _, failure := range []string{"blocks", "store.json", "scratch"} {
		t.Run(failure, func(t *testing.T) {
			f := newArchive(t)
			ctx := t.Context()
			for range 2 {
				_, err := f.Run(ctx, "web")
				must(t, err)
			}
			original := f.App.Config()
			original.Recovery = nil
			a, err := Open(ctx, original, Options{})
			must(t, err)
			t.Cleanup(func() { a.Close() })
			must(t, a.Verify(ctx, "archive", true))

			next := a.Config()
			next.Stores["renamed"] = next.Stores["archive"]
			delete(next.Stores, "archive")
			for name, s := range next.Sources {
				s.To = "renamed"
				next.Sources[name] = s
			}
			must(t, a.Reload(ctx, next))
			if failure == "scratch" {
				a.activeConfig().Limits.Disk.Max = "1B"
			} else {
				f.deny("GET", failure)
			}
			reject(t, a.Verify(ctx, "renamed", true))
			f.fault.Store(nil)
			must(t, a.Reload(ctx, original))
			key := config.Secret{File: f.dir + "/maintenance"}
			if expired, err := a.Prune(ctx, "archive", key, true); err == nil || len(expired) != 0 {
				t.Fatalf("prune after reload retired %d, err %v", len(expired), err)
			}
			must(t, a.Close())

			reopened, err := Open(ctx, original, Options{})
			must(t, err)
			defer reopened.Close()
			for part := 0; part <= 2; part++ {
				if part > 0 {
					must(t, reopened.Verify(ctx, "archive", false))
				}
				expired, err := reopened.Prune(ctx, "archive", key, true)
				if err == nil || len(expired) != 0 {
					t.Fatalf("prune after %d partial checks retired %d, err %v", part, len(expired), err)
				}
			}
			must(t, reopened.Verify(ctx, "archive", true))
			expired, err := reopened.Prune(ctx, "archive", key, true)
			must(t, err)
			if len(expired) != 1 {
				t.Fatalf("retired %d after full verification, want 1", len(expired))
			}
		})
	}
}

func TestRepositoryHoldPreservesPrivateFiles(t *testing.T) {
	c := new(config.Config)
	c.Runtime.State = t.TempDir()
	path := repositoryHoldPath(c, "archive")
	c.Keychain.File = path
	_, err := holdRepository(c, path)
	reject(t, err)
	c.Keychain.File = ""
	_, err = holdRepository(c, path+"/missing")
	reject(t, err)

	must(t, os.WriteFile(path, []byte("unrelated"), 0400))
	_, err = holdRepository(c, path)
	reject(t, err)
	data, err := os.ReadFile(path)
	must(t, err)
	if string(data) != "unrelated" {
		t.Fatal("overwrote an unrelated file")
	}
	must(t, os.Remove(path))
	held, err := holdRepository(c, path)
	must(t, err)
	if held {
		t.Fatal("new marker reported a previous failure")
	}
	must(t, os.Link(path, path+".alias"))
	_, err = holdRepository(c, path)
	reject(t, err)
}
