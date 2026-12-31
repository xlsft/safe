package engine

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestMissingReceiptBlocksVerificationCaptureAndPrune(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	c := f.plan(t, func(s string) string { return strings.Replace(s, "min_size: 3B", "max_deletion: 0%", 1) })
	app, err := Open(ctx, c, Options{})
	must(t, err)
	first, err := app.Run(ctx, "web")
	must(t, err)
	must(t, app.Verify(ctx, "archive", true))
	for _, name := range []string{"one", "two", "three"} {
		must(t, os.WriteFile(f.dir+"/tree/"+name, []byte(name), 0600))
	}
	last, err := app.Run(ctx, "web")
	must(t, err)
	r, err := app.repository(ctx, c, "archive", nil)
	must(t, err)
	// The previous full check covered exactly the rows that remain.
	recoverLast := removeReceipt(t, r, last, "commits")
	if _, err = app.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true); !errors.Is(err, repo.ErrCorrupt) {
		t.Error("accepted loss after a successful verification")
	}
	recoverLast()
	must(t, app.Verify(ctx, "archive", false))
	must(t, app.Close())
	recoverLast = removeReceipt(t, r, last, "commits")
	fresh, err := Open(ctx, c, Options{})
	must(t, err)
	defer fresh.Close()
	for _, name := range []string{"one", "two", "three"} {
		must(t, os.Remove(f.dir+"/tree/"+name))
	}
	for _, full := range []bool{false, true, true} {
		if err := fresh.Verify(ctx, "archive", full); !errors.Is(err, repo.ErrCorrupt) {
			t.Errorf("verified missing publication, full=%v", full)
		}
	}
	if got, err := fresh.Run(ctx, "web"); !errors.Is(err, repo.ErrCorrupt) || got.Baseline == first.ID {
		t.Errorf("captured using stale baseline: %v, %v", got, err)
	}
	recoverLast()
	must(t, fresh.Verify(ctx, "archive", true))
	if got, err := fresh.Run(ctx, "web"); !errors.Is(err, ErrHeld) || got.Reason != "max_deletion" || got.Baseline != last.ID {
		t.Fatalf("lost guard after repair: %v, %v", got, err)
	}
}

func removeReceipt(t *testing.T, r *repo.Repo, s repo.Snapshot, kind string) func() {
	t.Helper()
	ctx := t.Context()
	var key string
	must(t, r.Storage.Walk(ctx, "v1/shared/"+kind+"/", func(k string, _ time.Time) error {
		if strings.HasSuffix(k, "/"+s.Run) {
			key = k
		}
		return nil
	}))
	if key == "" {
		t.Fatal("missing fixture receipt")
	}
	data, err := r.Storage.Get(ctx, key, 1<<20)
	must(t, err)
	must(t, r.Storage.Delete(ctx, key))
	return func() { must(t, r.Storage.Create(ctx, key, data)) }
}

func TestReceiptHistorySurvivesReviewAndRetirement(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	first, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	for _, approve := range []bool{false, true} {
		held, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Verify(ctx, "archive", false))
		restore := removeReceipt(t, r, held, "holds")
		reject(t, f.Verify(ctx, "archive", true))
		restore()
		must(t, f.Review(ctx, "web", held.ID, approve))
		if approve {
			// The old hold becomes visible again if its approval vanishes.
			restoreApproval := removeReceipt(t, r, held, "commits")
			reject(t, f.Review(ctx, "web", held.ID, false))
			reject(t, f.Verify(ctx, "archive", true))
			restoreApproval()
		}
		must(t, f.Verify(ctx, "archive", false))
		must(t, f.Verify(ctx, "archive", true))
	}
	// Losing an older receipt is detectable even with the latest intact.
	restore := removeReceipt(t, r, first, "commits")
	reject(t, f.Verify(ctx, "archive", true))
	restore()
	must(t, f.Verify(ctx, "archive", true))
	retired, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
	must(t, err)
	if len(retired) != 1 || retired[0].ID != first.ID {
		t.Fatalf("unexpected retirement: %v", retired)
	}
	must(t, f.Verify(ctx, "archive", true))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("abc"), 0600))
	_, err = f.Run(ctx, "web")
	must(t, err)
}

func TestReceiptCheckpointImportsExistingSources(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	// A previous release, or a crash after the remote PUT and before
	// updating local state. No source has been configured for these rows.
	publish := func() repo.Snapshot {
		w := r.Begin(ctx, "old", "server", "root", repo.Nonce())
		must(t, w.Add(repo.Entry{Path: []byte("item"), Kind: "file", Size: 1}, strings.NewReader("x")))
		s, err := w.Finish()
		must(t, err)
		s, err = r.Commit(ctx, s, "")
		must(t, err)
		return s
	}
	first := publish()
	must(t, f.Verify(ctx, "archive", true))
	restore := removeReceipt(t, r, first, "commits")
	reject(t, f.Verify(ctx, "archive", true))
	publish()
	reject(t, f.Verify(ctx, "archive", true))
	restore()
	must(t, f.Verify(ctx, "archive", true))
	_, _, pins, err := checkedHistory(ctx, c, r, "old")
	must(t, err)
	path := pins.path("old")
	info, err := os.Stat(path)
	must(t, err)
	if info.Size() > 512 || info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected checkpoint: %v", info)
	}
	// A rejected state update cannot erase the last trusted checkpoint.
	pins.observe(first)
	limited := *c
	limited.Limits.Disk.Max = "1B"
	reject(t, pins.save(&limited))
	must(t, f.Verify(ctx, "archive", true))
	must(t, os.Chmod(path, 0644))
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.Chmod(path, 0600))
	must(t, os.WriteFile(path, []byte("{}"), 0600))
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0700))
	reject(t, pins.save(c))
	reject(t, f.Verify(ctx, "archive", true))
}
