package network

import (
	"net/http"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
)

func TestCommandReloadDuringAdmission(t *testing.T) {
	for _, action := range []string{"poll", "command"} {
		t.Run(action, func(t *testing.T) {
			vault, client, cfg, log := commandPair(t)
			bucket, dir := networkStore(t)
			local := vault.app.Config().Stores["archive"]
			local.S3.Bucket = bucket
			local.Repository.Identity.File = dir + "/key"
			cfg.Stores = map[string]config.Store{"local": local}
			ctx := t.Context()
			app, err := engine.Open(ctx, cfg, engine.Options{AllowHooks: true, Forward: client.Forward})
			must(t, err)
			defer app.Close()
			must(t, app.Init(ctx, "local"))
			job, err := vault.queue("", Request{Source: "web/system"})
			must(t, err)
			old := client.http.Transport
			client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
				var q Request
				must(t, decode(r.Header.Get("X-Safe"), &q))
				res, err := old.RoundTrip(r)
				if q.Action == action && q.Selector == "" {
					next := app.Config()
					s := next.Sources["system"]
					s.Parent = ""
					s.To = "local"
					next.Sources["system"] = s
					must(t, app.Reload(ctx, next))
				}
				return res, err
			})
			sender := hub{app: app}
			must(t, sender.step(ctx, client))
			rows, err := app.Snapshots(ctx, "local", false)
			must(t, err)
			if app.Config().Sources["system"].To != "local" || len(rows) != 0 {
				t.Fatalf("expected a reloaded, empty local archive, got %v", rows)
			}
			rows, err = vault.app.Snapshots(ctx, "archive", false)
			must(t, err)
			vault.Lock()
			got := vault.data.job("web/system")
			vault.Unlock()
			hooks, err := os.ReadFile(log)
			if action == "poll" {
				if got.ID != job.ID || got.Result != "failed" || len(rows) != 0 || !os.IsNotExist(err) {
					t.Fatalf("withdrawn route: %v, snapshots %v, hooks %q (%v)", got, rows, hooks, err)
				}
				return
			}
			must(t, err)
			if got.ID != job.ID || got.Result != "completed" || len(rows) != 1 || rows[0].Run != job.ID || string(hooks) != "before\nafter\n" {
				t.Fatalf("admitted command: %v, snapshots %v, hooks %q", got, rows, hooks)
			}
		})
	}
}
