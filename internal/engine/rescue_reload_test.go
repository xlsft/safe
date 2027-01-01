package engine

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

func rescueWriter(t *testing.T) (*archive, *config.Config, func(string) error) {
	t.Helper()
	f := newArchive(t)
	ctx := t.Context()
	cfg := f.plan(t, func(plan string) string {
		return strings.Replace(plan, "prefix: backup/", "prefix: backup/, credentials: {key: archive_writer}", 1)
	})
	chain := secret.From(cfg)
	put := func(name string) error {
		return chain.Put("archive_writer", []byte(`{"access_key_id":"`+name+`","secret_access_key":"test"}`))
	}
	must(t, put("previous"))
	must(t, f.Reload(ctx, cfg))
	return f, cfg, put
}

func TestRescueFailedReloadAfterKeychainPut(t *testing.T) {
	f, cfg, put := rescueWriter(t)
	ctx := t.Context()
	var lastWriter atomic.Value
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			return
		}
		_, credentials, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		writer, _, _ := strings.Cut(credentials, "/")
		lastWriter.Store(writer)
		if writer == "readonly" {
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	})
	f.fault.Store(&h)
	run := func(want string) {
		t.Helper()
		lastWriter.Store("")
		_, err := f.Run(ctx, "web")
		if got := lastWriter.Load(); got != want {
			t.Fatalf("snapshot writer = %q, want %q (run error %v)", got, want, err)
		}
		must(t, err)
	}
	run("previous")
	must(t, put("readonly"))
	reject(t, f.Reload(ctx, cfg))
	if lastWriter.Load() != "readonly" {
		t.Fatal("reload did not attempt the candidate recovery export")
	}
	run("previous")

	must(t, put("replacement"))
	f.deny("GET", "/recovery/")
	reject(t, f.Reload(ctx, cfg))
	f.fault.Store(&h)
	run("previous")

	must(t, f.Reload(ctx, cfg))
	run("replacement")
}

func TestRescueKeychainChangeDuringExport(t *testing.T) {
	f, _, put := rescueWriter(t)
	ctx := t.Context()
	must(t, put("candidate"))

	var changed, used atomic.Bool
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/store.json") && changed.CompareAndSwap(false, true) {
			// Edit the live file after store access begins but before the bundle PUT.
			if err := put("later"); err != nil {
				t.Error(err)
			}
		}
		if r.Method == http.MethodPut {
			if !strings.Contains(r.Header.Get("Authorization"), "Credential=candidate/") {
				http.Error(w, "unexpected writer", http.StatusForbidden)
			}
			used.Store(true)
		}
	})
	f.fault.Store(&h)
	_, err := f.ExportRecovery(ctx)
	must(t, err)
	if !changed.Load() || !used.Swap(false) {
		t.Fatal("expected keychain edit before export publication")
	}
	_, err = f.Run(ctx, "web")
	must(t, err)
	if !used.Load() {
		t.Fatal("no snapshot written")
	}
}
