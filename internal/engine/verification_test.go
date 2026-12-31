package engine

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
)

func TestLargeVerificationInventory(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, e := f.repository(ctx, c, "archive", nil)
	must(t, e)
	path := c.Runtime.State + "/verify-archive.json"
	row := repo.Snapshot{ID: strings.Repeat("a", 64), Root: repo.Root{Prefix: strings.Repeat("x", 1<<20)}}
	rows := make([]repo.Snapshot, 17)
	for i := range rows {
		rows[i] = row
	}
	v := verification{ID: r.ID, Cursor: 1, Parts: 2, Inventory: inventory(rows, nil)}
	must(t, v.freeze(c, path, rows))
	must(t, v.save(c, path))
	raw, e := secret.File(path, true)
	must(t, e)
	var resumed verification
	must(t, json.Unmarshal(raw, &resumed))
	if len(resumed.Pages) < 3 || resumed.Cursor != 1 || resumed.Rows != nil {
		t.Fatal("inventory was not paged")
	}
	total := 0
	must(t, resumed.eachPage(path, func(page []repo.Snapshot) error {
		total += len(page)
		return nil
	}))
	if total != len(rows) {
		t.Fatal(total)
	}
	reject(t, resumed.eachPage(path, func([]repo.Snapshot) error { return errors.New("read failed") }))
	must(t, os.WriteFile(resumed.pagePath(path, 0), []byte("[]"), 0600))
	reject(t, f.Verify(ctx, "archive", false))
	must(t, os.Remove(resumed.pagePath(path, 0)))
	reject(t, f.Verify(ctx, "archive", false))
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	reject(t, e)
	must(t, f.Verify(ctx, "archive", true))
	if _, e = os.Stat(resumed.pagePath(path, 1)); !os.IsNotExist(e) {
		t.Fatal("obsolete verification page retained")
	}

	// An interrupted older version may already have written one oversized file.
	v.Rows = rows
	v.Pages = nil
	reject(t, v.save(c, path))
	legacy, e := json.Marshal(v)
	must(t, e)
	must(t, os.WriteFile(path, legacy, 0600))
	reject(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", true))
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	must(t, e)
}

func TestVerificationInventoryErrors(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	path := c.Runtime.State + "/verify-archive.json"
	must(t, os.WriteFile(path, []byte("{"), 0600))
	reject(t, f.Verify(ctx, "archive", false))
	v := verification{ID: "different", Inventory: inventory(nil, nil)}
	must(t, v.save(c, path))
	_, e := f.Prune(ctx, "archive", config.Secret{}, true)
	reject(t, e)
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	reject(t, e)
	v.Rows = []repo.Snapshot{{ID: "unexpected"}}
	reject(t, v.eachPage(path, func([]repo.Snapshot) error { return nil }))
	v.Rows[0].Completed = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	reject(t, v.save(c, path))
	reject(t, v.freeze(c, path, v.Rows))
	c.Limits.Disk.Max = "1B"
	row := repo.Snapshot{Root: repo.Root{Prefix: strings.Repeat("x", journalLimit/4)}}
	reject(t, v.freeze(c, path, []repo.Snapshot{row, row}))
}

func TestInterruptedVerificationPagePublication(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	path := c.Runtime.State + "/verify-archive.json"
	r, e := f.repository(ctx, c, "archive", nil)
	must(t, e)
	row := repo.Snapshot{Root: repo.Root{Prefix: strings.Repeat("a", journalLimit/4)}}
	rows := []repo.Snapshot{row, row}
	current := verification{ID: r.ID, Cursor: 1, Parts: 2, Inventory: inventory(rows, nil)}
	must(t, current.freeze(c, path, rows))
	must(t, current.save(c, path))

	// Stop between writing replacement pages and publishing their cursor.
	row.Prefix = strings.Repeat("b", journalLimit/4)
	next := verification{ID: r.ID, Parts: 3}
	must(t, next.freeze(c, path, []repo.Snapshot{row, row}))
	must(t, current.eachPage(path, func([]repo.Snapshot) error { return nil }))
	other := next.pagePath(path+"-elsewhere", 0)
	must(t, os.WriteFile(other, []byte("unrelated"), 0600))
	budget := c.Limits.Disk.Max
	c.Limits.Disk.Max = "1B"
	reject(t, f.Verify(ctx, "archive", true))
	c.Limits.Disk.Max = budget
	if _, e = os.Stat(next.pagePath(path, 0)); !os.IsNotExist(e) {
		t.Fatal("abandoned pages survived the disk reservation failure")
	}
	must(t, current.eachPage(path, func([]repo.Snapshot) error { return nil }))
	_, e = os.Stat(other)
	must(t, e)
	must(t, f.Verify(ctx, "archive", true))
	if _, e = os.Stat(current.pagePath(path, 0)); !os.IsNotExist(e) {
		t.Fatal("obsolete generation retained after full verification")
	}
	current.Generation = "../invalid"
	reject(t, current.eachPage(path, func([]repo.Snapshot) error { return nil }))
	reject(t, reclaimPages(c, path+"/absent", ""))
}

func TestFullVerifyDropsLegacyRowsBeforeReservingScratch(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, e := f.repository(ctx, c, "archive", nil)
	must(t, e)
	path := c.Runtime.State + "/verify-archive.json"
	old := verification{ID: r.ID, Parts: 2, Cursor: 1, Rows: []repo.Snapshot{{Root: repo.Root{Prefix: strings.Repeat("a", 2<<20)}}}}
	must(t, old.save(c, path))
	c.Limits.Disk.Max = "1MiB"
	must(t, f.Verify(ctx, "archive", true))
	data, e := secret.File(path, true)
	must(t, e)
	if len(data) > 1024 {
		t.Fatal("inline inventory retained after full verification")
	}
}

func TestVerificationPreservesPrivateFiles(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	path := c.Runtime.State + "/verify-archive.json"
	marker := verificationBase(path) + ".failed"
	page := verification{Generation: strings.Repeat("a", 32)}.pagePath(path, 0)
	old := c.Keychain.File
	for _, name := range []string{path + ".failed", path + ".page-" + strings.Repeat("a", 32) + "-0"} {
		okFile := []byte("unrelated")
		must(t, os.WriteFile(name, okFile, 0600))
		c.Keychain.File = name
		must(t, f.Verify(ctx, "archive", true))
		b, e := os.ReadFile(name)
		must(t, e)
		if string(b) != string(okFile) {
			t.Fatal("changed unrelated file")
		}
	}
	for _, name := range []string{path, marker, page} {
		for _, alias := range []bool{false, true} {
			c.Keychain.File = name
			must(t, os.WriteFile(name, []byte(`{"ID":"test"}`), 0600))
			if alias {
				c.Keychain.File = f.dir + "/alias"
				must(t, os.Symlink(name, c.Keychain.File))
			}
			reject(t, f.Verify(ctx, "archive", true))
			b, e := os.ReadFile(name)
			must(t, e)
			if string(b) != `{"ID":"test"}` {
				t.Fatal("changed private file", name)
			}
			if alias {
				must(t, os.Remove(c.Keychain.File))
			}
			must(t, os.Remove(name))
		}
	}
	c.Keychain.File = old
	must(t, os.WriteFile(marker, []byte("unrelated"), 0600))
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.Remove(marker))
	must(t, f.Verify(ctx, "archive", true))
}

func TestVerificationRejectsRedirectedPageDirectory(t *testing.T) {
	f := newArchive(t)
	dir := f.Config().Runtime.State + "/.safe-verify"
	must(t, os.Symlink(t.TempDir(), dir))
	reject(t, f.Verify(t.Context(), "archive", true))
}

func TestFailureHoldRejectsReplacedCursorAndAliases(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	must(t, f.Verify(ctx, "archive", true))
	path := c.Runtime.State + "/verify-archive.json"
	previous, err := os.Stat(path)
	must(t, err)
	alias := f.dir + "/alias"
	must(t, os.Link(path, alias))
	reject(t, holdCursor(path, previous))
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.Remove(path))
	reject(t, holdCursor(path, previous))
	must(t, os.Symlink(alias, path))
	reject(t, holdCursor(path, previous))
	must(t, os.Remove(path))
	must(t, os.WriteFile(path, []byte("replacement"), 0600))
	reject(t, holdCursor(path, previous))
	for _, file := range []string{alias, path} {
		info, err := os.Stat(file)
		must(t, err)
		if info.Mode().Perm() != 0600 {
			t.Fatal("changed permissions of an unrelated file")
		}
	}
}

func TestFullVerificationPreservesOversizedCredentialAlias(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	path := c.Runtime.State + "/verify-archive.json"
	must(t, os.WriteFile(path, []byte("credential"), 0600))
	must(t, os.Truncate(path, journalLimit+1))
	before, err := os.Stat(path)
	must(t, err)
	c.Keychain.File = f.dir + "/credential"
	must(t, os.Symlink(path, c.Keychain.File))
	reject(t, f.Verify(t.Context(), "archive", true))
	after, err := os.Stat(c.Keychain.File)
	must(t, err)
	if !os.SameFile(before, after) || before.Size() != after.Size() || before.Mode() != after.Mode() {
		t.Fatal("full verification replaced a private file")
	}
}
