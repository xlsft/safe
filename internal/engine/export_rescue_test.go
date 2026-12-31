package engine

import (
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestRestoreByIDWithDamagedSiblingReceipt(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	web, err := f.Run(ctx, "web")
	must(t, err)
	other, err := f.Run(ctx, "files")
	must(t, err)
	f.deny("GET", "/"+other.Run)
	_, err = f.Snapshots(ctx, "archive", false)
	reject(t, err) // listing must still report unreadable receipts

	raw, err := os.ReadFile(f.dir + "/safe.yaml")
	must(t, err)
	store, _, _ := strings.Cut(string(raw), "recovery:")
	must(t, os.WriteFile(f.dir+"/rescue.yaml", []byte(store), 0600))
	cfg, err := config.LoadRecovery(f.dir + "/rescue.yaml")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
	rescue, err := Open(ctx, cfg, Options{})
	must(t, err)
	defer rescue.Close()
	for _, ref := range []string{web.ID, "web@" + web.ID} {
		t.Run(ref, func(t *testing.T) {
			dest := t.TempDir() + "/restored"
			must(t, rescue.Restore(ctx, "archive", ref, dest))
			data, err := os.ReadFile(dest + "/item")
			must(t, err)
			if string(data) != "abc" {
				t.Fatalf("restored %q", data)
			}
		})
	}
	for _, ref := range []string{"files@" + web.ID, "web@" + web.Tag, "web@latest", other.ID} {
		_, _, err := rescue.Lookup(ctx, "archive", ref)
		reject(t, err)
	}
	_, _, err = f.Lookup(ctx, "elsewhere", "web@"+web.ID)
	reject(t, err)
}
