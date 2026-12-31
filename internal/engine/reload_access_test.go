package engine

import (
	"os"
	"testing"

	"filippo.io/age"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

func TestReloadChecksChangedStoreWithoutRecovery(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	cfg := f.Config()
	cfg.Recovery = nil
	app, err := Open(ctx, cfg, Options{})
	must(t, err)
	defer app.Close()

	original := cfg.Stores["archive"]
	reload := func(store config.Store) error {
		next := *cfg
		next.Stores = map[string]config.Store{"archive": store}
		return app.Reload(ctx, &next)
	}
	other, err := age.GenerateX25519Identity()
	must(t, err)
	must(t, os.WriteFile(f.dir+"/wrong", []byte(other.String()), 0600))
	for _, ref := range []config.Secret{
		{File: f.dir + "/missing"},
		{File: f.dir + "/wrong"},
		{Key: "missing"},
	} {
		store := original
		store.Repository.Identity = ref
		reject(t, reload(store))
		if app.Config().Stores["archive"].Repository.Identity != original.Repository.Identity {
			t.Fatal("failed reload replaced repository identity")
		}
	}
	store := original
	store.S3.Credentials = config.Secret{File: f.dir + "/missing"}
	reject(t, reload(store))
	_, err = app.Run(ctx, "web")
	must(t, err)

	must(t, secret.From(cfg).Put("archive", []byte(f.online.String())))
	store = original
	store.Repository.Identity = config.Secret{Key: "archive"}
	must(t, reload(store))
	if app.Config().Stores["archive"].Repository.Identity != store.Repository.Identity {
		t.Fatal("valid keychain reference not activated")
	}

	// Changing only a schedule or limit must not require live store access.
	f.deny("GET", "store.json")
	next := *app.Config()
	next.Limits.Timeout = "4h"
	must(t, app.Reload(ctx, &next))
}
