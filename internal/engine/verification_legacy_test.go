package engine

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestOversizedVerificationPreservesRepositoryBinding(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	original, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	path := c.Runtime.State + "/verify-archive.json"

	// v0.2 stored the entire frozen inventory inline without a checksum.
	rows := make([]repo.Snapshot, 17)
	prefix := strings.Repeat("x", 1<<20)
	for i := range rows {
		rows[i] = repo.Snapshot{ID: repo.Nonce() + repo.Nonce(), Root: repo.Root{Prefix: prefix}}
	}
	legacy, err := json.Marshal(struct {
		ID            string
		Parts, Cursor int
		Rows          []repo.Snapshot
		Failed        bool
	}{original.ID, 2, 1, rows, false})
	must(t, err)
	if len(legacy) <= journalLimit {
		t.Fatal("expected an oversized legacy journal")
	}
	must(t, os.WriteFile(path, legacy, 0600))

	app := openAlternateArchive(t, f)
	for range 2 {
		reject(t, app.Verify(ctx, "archive", true))
	}
	must(t, f.Verify(ctx, "archive", true))
	current, info, err := readCursor(c, path, false)
	must(t, err)
	if current.ID != original.ID || current.Failed || info.Size() > journalLimit {
		t.Fatal("full verification failed to migrate the original binding")
	}
}

func TestOversizedVerificationRequiresReadableBinding(t *testing.T) {
	c := new(config.Config)
	c.Runtime.State = t.TempDir()
	c.Defaults()
	path := c.Runtime.State + "/verify-archive.json"
	write := func(prefix string) {
		must(t, os.WriteFile(path, []byte(prefix), 0600))
		must(t, os.Truncate(path, journalLimit+1))
	}
	for _, invalid := range []string{
		`["ID","other"]`, `{"Rows":[{"ID":"nested"}]}`, `{"ID":""}`, `{"ID":123}`,
		`{"ID":"` + strings.Repeat("a", 8192) + `"}`,
	} {
		write(invalid)
		_, _, err := readCursor(c, path, true)
		reject(t, err)
	}
	// Damaged progress after the ID can be discarded by a full check.
	id := repo.Nonce()
	write(`{"ID":"` + id + `","Rows":[`)
	v, info, err := readCursor(c, path, true)
	must(t, err)
	if v.ID != id || !v.Failed || v.Rows != nil {
		t.Fatal("full verification lost the binding or trusted damaged progress")
	}

	// Opening the prefix must still refer to the file checked by readCursor.
	must(t, os.Rename(path, path+".old"))
	_, err = legacyCursorID(path, info)
	reject(t, err)
	write(`{"ID":"other"}`)
	_, err = legacyCursorID(path, info)
	reject(t, err)
}

func openAlternateArchive(t *testing.T, f *archive) *App {
	t.Helper()
	ctx := t.Context()
	other := f.plan(t, func(plan string) string {
		return strings.Replace(plan, "backup/", "other/", 1)
	})
	app, err := Open(ctx, other, Options{})
	must(t, err)
	t.Cleanup(func() { app.Close() })
	must(t, app.Init(ctx, "archive"))
	return app
}

func TestLegacyVerificationMarkerBindsRepository(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	must(t, f.Verify(ctx, "archive", true))
	path := c.Runtime.State + "/verify-archive.json"
	// Before v0.3.2 a failed write could leave only the renamed cursor.
	must(t, os.Rename(path, verificationBase(path)+".failed"))
	app := openAlternateArchive(t, f)
	for range 2 {
		reject(t, app.Verify(ctx, "archive", true))
	}
	must(t, f.Verify(ctx, "archive", true))
}

func TestVerificationReconcilesFailureMarker(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	path := c.Runtime.State + "/verify-archive.json"
	marker := verificationBase(path) + ".failed"
	must(t, prepareVerification(path))
	// The current marker carries no repository binding of its own.
	pending := []byte(`{"ID":"pending"}`)
	must(t, os.WriteFile(marker, pending, 0600))
	must(t, f.Verify(ctx, "archive", true))
	must(t, os.WriteFile(marker, pending, 0600))
	must(t, f.Verify(ctx, "archive", true))

	// If both files survived a crash, their bindings must agree.
	cursor, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(marker, []byte(`{"ID":"`+repo.Nonce()+`"}`), 0600))
	reject(t, f.Verify(ctx, "archive", true))
	must(t, os.WriteFile(marker, cursor, 0600))
	must(t, f.Verify(ctx, "archive", true))
}
