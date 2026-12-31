package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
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

func TestCorruptVerificationCursorRequiresFullCheck(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", false))
	path := c.Runtime.State + "/verify-archive.json"
	before, err := os.ReadFile(path)
	must(t, err)
	corrupt := bytes.Replace(before, []byte(`"Cursor":1`), []byte(`"Cursor":3`), 1)
	if bytes.Equal(before, corrupt) {
		t.Fatal("missing partial cursor")
	}
	must(t, os.WriteFile(path, corrupt, 0600))
	must(t, f.Close())
	f.App, err = Open(ctx, c, Options{})
	must(t, err)
	reject(t, f.Verify(ctx, "archive", false))
	key := config.Secret{File: f.dir + "/maintenance"}
	_, err = f.Prune(ctx, "archive", key, true)
	reject(t, err)
	f.deny("GET", "/blocks/")
	reject(t, f.Verify(ctx, "archive", true))
	f.fault.Store(nil)
	_, err = f.Prune(ctx, "archive", key, true)
	reject(t, err)
	must(t, f.Verify(ctx, "archive", true))
	_, err = f.Prune(ctx, "archive", key, true)
	must(t, err)
}

func TestVerificationCursorConsistency(t *testing.T) {
	c := new(config.Config)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Defaults()
	path := c.Runtime.State + "/verify-archive.json"
	sum := inventory(nil, nil)
	inline := verification{ID: "archive", Parts: 4, Cursor: 1, Inventory: sum, Rows: []repo.Snapshot{}}
	// Legacy cursors lack checksums. Validate fields before trusting them.
	writeLegacy := func(v verification) error {
		b, err := json.Marshal(v)
		must(t, err)
		must(t, os.WriteFile(path, b, 0600))
		_, _, err = readCursor(c, path, false)
		return err
	}
	must(t, writeLegacy(inline))
	for _, mutate := range []func(*verification){
		func(v *verification) { v.Cursor = -1 },
		func(v *verification) { v.Cursor = v.Parts },
		func(v *verification) { v.Cursor = 0 },
		func(v *verification) { v.Parts = 0 },
		func(v *verification) { v.Parts = 257 },
		func(v *verification) { v.ID = "" },
		func(v *verification) { v.Inventory = "" },
		func(v *verification) { v.Rows = nil },
		func(v *verification) { v.Rows = []repo.Snapshot{{ID: "new"}} },
		func(v *verification) { v.Generation = repo.Nonce() },
		func(v *verification) { v.Pages = []string{sum}; v.Generation = repo.Nonce() },
		func(v *verification) { v.Rows = nil; v.Pages = []string{sum} },
		func(v *verification) { v.Rows = nil; v.Pages = []string{"bad"}; v.Generation = repo.Nonce() },
	} {
		v := inline
		mutate(&v)
		reject(t, writeLegacy(v))
	}
	must(t, inline.save(c, path))
	b, err := os.ReadFile(path)
	must(t, err)
	// The partition is in range, but the checksum must detect the change.
	must(t, os.WriteFile(path, bytes.Replace(b, []byte(`"Cursor":1`), []byte(`"Cursor":3`), 1), 0600))
	_, _, err = readCursor(c, path, false)
	reject(t, err)
	reset, _, err := readCursor(c, path, true)
	must(t, err)
	if reset.ID != inline.ID || !reset.Failed || reset.Cursor != 0 || reset.Rows != nil {
		t.Fatal("full verification trusted corrupt progress")
	}
}
