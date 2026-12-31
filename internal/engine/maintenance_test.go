package engine

import (
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/repository"
)

func TestVerificationRequiredForPrune(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	var events []string
	f.opts.OnEvent = func(v event.Event) { events = append(events, v.Kind) }
	credentials := config.Secret{File: f.dir + "/maintenance"}
	prune := func() error { _, e := f.Prune(ctx, "archive", credentials, true); return e }
	verify := func() error { return f.Verify(ctx, "archive", true) }
	reject(t, prune())
	path := c.Runtime.State + "/verify-archive.json"
	must(t, os.WriteFile(path, []byte(`{"ID":"different"}`), 0600))
	reject(t, verify())
	reject(t, prune())
	must(t, os.Chmod(path, 0644))
	reject(t, verify())
	must(t, os.Remove(path))
	_, e := f.Run(ctx, "web")
	must(t, e)
	budget := c.Limits.Disk.Max
	c.Limits.Disk.Max = "1B"
	reject(t, verify())
	c.Limits.Disk.Max = budget
	f.deny("HEAD", "/blocks/")
	reject(t, f.Verify(ctx, "archive", false))
	reject(t, prune())
	f.deny("GET", "/blocks/")
	reject(t, verify())
	reject(t, prune())
	f.fault.Store(nil)
	must(t, verify())
	if !slices.Contains(events, "verify_failed") || events[len(events)-1] != "verify_recovered" {
		t.Fatal(events)
	}
	must(t, f.Verify(ctx, "archive", false))
	reject(t, prune())
	must(t, f.Verify(ctx, "archive", false))
	c.Runtime.Timezone = "bad zone"
	reject(t, prune())
	c.Runtime.Timezone = "UTC"
	f.deny("GET", "/holds/")
	reject(t, prune())
	f.fault.Store(nil)
	must(t, prune())
}

func TestInterruptedCatalog(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	f.deny("GET", "/commits/")
	_, e := f.Run(ctx, "web")
	reject(t, e)
	_, e = f.Snapshots(ctx, "archive", false)
	reject(t, e)
	_, _, e = f.Lookup(ctx, "archive", "id")
	reject(t, e)
	_, e = f.Prune(ctx, "archive", config.Secret{}, false)
	reject(t, e)
	reject(t, f.Verify(ctx, "archive", false))
	f.refresh(ctx, f.Config())
	f.deny("GET", "/holds/")
	_, e = f.Run(ctx, "web")
	reject(t, e)
	reject(t, f.Review(ctx, "web", "id", true))
	reject(t, f.Verify(ctx, "archive", true))
	for _, fault := range []struct{ method, key string }{{"PUT", "/manifests/"}, {"PUT", "/commits/"}, {"GET", "/manifests/"}} {
		f.deny(fault.method, fault.key)
		_, e = f.Run(ctx, "web")
		reject(t, e)
	}
	f.fault.Store(nil)
	rows, e := f.Snapshots(ctx, "archive", false)
	must(t, e)
	if len(rows) > 0 {
		t.Fatal("partial snapshot became visible")
	}
}

func TestReplayAndHold(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	id := repository.Nonce()
	first, e := f.run(ctx, "web", id)
	must(t, e)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	same, e := f.run(ctx, "web", id)
	must(t, e)
	if first.ID != same.ID {
		t.Fatal("duplicate occurrence")
	}
	held, e := f.Run(ctx, "web")
	if !errors.Is(e, ErrHeld) {
		t.Fatal(e)
	}
	again, e := f.Run(ctx, "web")
	if !errors.Is(e, ErrHeld) || again.ID != held.ID {
		t.Fatal("ignored pending hold")
	}
	c.Sources["web"].Server.Include = []string{"/item"}
	reject(t, f.Review(ctx, "web", held.ID, true))
	_, snapshot, e := f.Lookup(ctx, "archive", "web@latest")
	must(t, e)
	if snapshot.ID != first.ID {
		t.Fatal("hold advanced latest")
	}
	must(t, f.Review(ctx, "web", held.ID, false))
}

func TestVerificationOpenFailureRevokesPrune(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, e := f.Run(ctx, "web")
	must(t, e)
	must(t, f.Verify(ctx, "archive", true))
	var events []string
	f.opts.OnEvent = func(v event.Event) { events = append(events, v.Kind) }
	f.deny("GET", "store.json")
	reject(t, f.Verify(ctx, "archive", true))
	f.fault.Store(nil)
	prune := func() error {
		_, e := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		return e
	}
	reject(t, prune())
	must(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", false))
	reject(t, prune())
	must(t, f.Verify(ctx, "archive", true))
	must(t, prune())
	if !slices.Equal(events, []string{"verify_failed", "verify_recovered"}) {
		t.Fatal(events)
	}
}

func TestVerificationJournalWriteFailureRevokesPrune(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	must(t, f.Verify(ctx, "archive", true))
	budget := c.Limits.Disk.Max
	c.Limits.Disk.Max = "1B"
	reject(t, f.Verify(ctx, "archive", true))
	cursor := c.Runtime.State + "/verify-archive.json"
	info, err := os.Lstat(cursor)
	must(t, err)
	if info.Mode().Perm() != 0400 {
		t.Fatal("failed check left a writable cursor")
	}
	c.Limits.Disk.Max = budget
	_, e := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	reject(t, e)
	// Losing the ability to write the failure flag must not look like
	// a fresh installation without any previous verification errors.
	must(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", false))
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	reject(t, e)
	must(t, f.Verify(ctx, "archive", true))
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	must(t, e)
	// Even a blocked fallback path must not leave the old success in place.
	must(t, os.Mkdir(verificationBase(c.Runtime.State+"/verify-archive.json")+".failed", 0700))
	c.Limits.Disk.Max = "1B"
	reject(t, f.Verify(ctx, "archive", true))
	c.Limits.Disk.Max = budget
	_, e = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	reject(t, e)
}

func TestPruneRequiresVerifiedInventory(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	first, e := f.Run(ctx, "web")
	must(t, e)
	prune := func() ([]repository.Snapshot, error) {
		return f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	}
	must(t, f.Verify(ctx, "archive", true))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("second"), 0600))
	_, e = f.Run(ctx, "web")
	must(t, e)
	_, e = prune()
	reject(t, e)
	must(t, f.Verify(ctx, "archive", false))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("third"), 0600))
	third, e := f.Run(ctx, "web")
	must(t, e)
	must(t, f.Verify(ctx, "archive", false))
	_, e = prune()
	reject(t, e)
	rows, e := f.Snapshots(ctx, "archive", false)
	must(t, e)
	if len(rows) != 3 || rows[2].ID != first.ID {
		t.Fatal("stale verification retired a snapshot")
	}
	must(t, f.Verify(ctx, "archive", true))
	expired, e := prune()
	must(t, e)
	if len(expired) != 2 {
		t.Fatal(expired)
	}
	// A later collection pass may use the verified survivors.
	_, e = prune()
	must(t, e)
	rows, e = f.Snapshots(ctx, "archive", false)
	must(t, e)
	if len(rows) != 1 || rows[0].ID != third.ID {
		t.Fatal(rows)
	}
}

func TestPartialVerificationWriteFailureRequiresFullScan(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	must(t, f.Verify(ctx, "archive", false))
	budget := c.Limits.Disk.Max
	c.Limits.Disk.Max = "1B"
	reject(t, f.Verify(ctx, "archive", false))
	c.Limits.Disk.Max = budget
	// Even two successful partial passes cannot clear a failed attempt.
	must(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", false))
	key := config.Secret{File: f.dir + "/maintenance"}
	_, err := f.Prune(ctx, "archive", key, true)
	reject(t, err)
	must(t, f.Verify(ctx, "archive", true))
	_, err = f.Prune(ctx, "archive", key, true)
	must(t, err)
}

func TestVerificationDirectoryErrorRevokesPrune(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new"), 0600))
	_, err = f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))
	dir := c.Runtime.State + "/.safe-verify"
	prune := func() error {
		_, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		return err
	}
	must(t, os.Chmod(dir, 0755))
	reject(t, prune())
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.Chmod(dir, 0700))
	reject(t, prune())
	must(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", false))
	reject(t, prune())
	rows, err := f.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(rows) != 2 {
		t.Fatal("premature retirement")
	}
	must(t, f.Verify(ctx, "archive", true))
	must(t, prune())
}

func TestVerificationDirectoryAndDiskFailureSurvivesRestart(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	old, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new"), 0600))
	current, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))

	dir := c.Runtime.State + "/.safe-verify"
	must(t, os.Chmod(dir, 0755))
	c.Limits.Disk.Reserve = "1048576MiB"
	reject(t, f.Verify(ctx, "archive", true))
	must(t, f.Close())
	must(t, os.Chmod(dir, 0700))

	// Reopen the original plan with the normal disk budget. Neither a
	// restart nor an entire partitioned cycle may clear the failed check.
	plan, err := config.Load(f.dir + "/safe.yaml")
	must(t, err)
	f.App, err = Open(ctx, plan, Options{})
	must(t, err)
	key := config.Secret{File: f.dir + "/maintenance"}
	for part := 0; part <= 2; part++ {
		if part != 0 {
			must(t, f.Verify(ctx, "archive", false))
		}
		if expired, err := f.Prune(ctx, "archive", key, true); err == nil || len(expired) != 0 {
			t.Fatalf("prune allowed after %d partial checks", part)
		}
	}
	must(t, f.Verify(ctx, "archive", true))
	expired, err := f.Prune(ctx, "archive", key, true)
	must(t, err)
	rows, err := f.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(expired) != 1 || expired[0].ID != old.ID || len(rows) != 1 || rows[0].ID != current.ID {
		t.Fatal("unexpected retirement after full verification")
	}
}

func TestLegacyVerificationMarkerSurvivesUpgrade(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	must(t, f.Verify(ctx, "archive", true))
	path := c.Runtime.State + "/verify-archive.json"
	// Releases before 0.3.2 moved the prior success into the page directory.
	must(t, os.Rename(path, verificationBase(path)+".failed"))
	must(t, f.Verify(ctx, "archive", false))
	must(t, f.Verify(ctx, "archive", false))
	key := config.Secret{File: f.dir + "/maintenance"}
	_, err := f.Prune(ctx, "archive", key, true)
	reject(t, err)
	must(t, f.Verify(ctx, "archive", true))
	_, err = f.Prune(ctx, "archive", key, true)
	must(t, err)
}
