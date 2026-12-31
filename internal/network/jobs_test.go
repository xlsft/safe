package network

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
)

// Exercise polling, admission and publication over authenticated HTTP/2
// without running a second polling loop in the background.
func commandPair(t *testing.T) (*hub, *Client, *config.Config, string) {
	t.Helper()
	bucket, d := networkStore(t)
	cfg := plan(t, fmt.Sprintf(`node: {name: vault, listen: "127.0.0.1:7543"}
stores:
  archive:
    s3: {profile: default, bucket: %s}
    repository: {identity: {file: %s/key}, block: 1MiB}
receive:
  backup: {to: archive, allow: [web/system]}
`, bucket, d))
	app, e := engine.Open(t.Context(), cfg, engine.Options{})
	must(t, e)
	t.Cleanup(func() { app.Close() })
	must(t, app.Init(t.Context(), "archive"))
	vault, e := openHub(app, nil)
	must(t, e)
	must(t, vault.create("demo"))
	id := NewIdentity()
	must(t, vault.update(func(d *registry) error {
		d.Members[id.ID()] = Member{Role: "node", Name: "web", Until: time.Now().Add(time.Hour)}
		return nil
	}))
	srv := httptest.NewUnstartedServer(vault)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{vault.id.pair()}, ClientAuth: tls.RequireAnyClientCert}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	profile := vault.profile()
	profile.URL = srv.URL
	client, e := Connect(profile, id)
	must(t, e)
	t.Cleanup(client.http.CloseIdleConnections)
	root, log := t.TempDir(), t.TempDir()+"/hooks"
	must(t, os.WriteFile(root+"/file", []byte("hello"), 0600))
	sender := plan(t, "node: {name: web, network: demo, parent: vault}\nsources:\n  system:\n    server: {local: true, root: "+root+"}\n    to: {parent: backup}\n    limits: {retries: 0}\n    schedule: {every: 24h}\n")
	hooks := &sender.Sources["system"].Server.Hooks
	hooks.Before = []string{"/bin/sh", "-c", `echo before >> "$1"`, "_", log}
	hooks.After = []string{"/bin/sh", "-c", `echo after >> "$1"`, "_", log}
	return vault, client, sender, log
}

func TestCommandReplacementBeforeReady(t *testing.T) {
	vault, client, cfg, log := commandPair(t)
	q := Request{Source: "web/system"}
	stale, e := vault.queue("", q)
	must(t, e)
	var fresh Reply
	app, e := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: func(ctx context.Context, offer engine.Offer, send engine.Capture) (repo.Snapshot, error) {
		if offer.Run == stale.ID {
			// Simulate expiry during a wait for a sender worker.
			must(t, vault.update(func(d *registry) error {
				j := d.Jobs[q.Source]
				j.RunUntil = time.Now().Add(-time.Second)
				d.Jobs[q.Source] = j
				return nil
			}))
			fresh, e = vault.queue("", q)
			must(t, e)
		}
		return client.Forward(ctx, offer, send)
	}})
	must(t, e)
	defer app.Close()
	sender := hub{app: app}
	must(t, sender.step(t.Context(), client))
	if fresh.ID == "" || fresh.ID == stale.ID {
		t.Fatal("did not replace command")
	}
	must(t, sender.step(t.Context(), client))
	got, e := os.ReadFile(log)
	must(t, e)
	if string(got) != "before\nafter\n" {
		t.Fatalf("hooks %q", got)
	}
	rows, e := vault.app.Snapshots(t.Context(), "archive", false)
	must(t, e)
	if len(rows) != 1 || rows[0].Run != fresh.ID {
		t.Fatalf("published wrong command: %v", rows)
	}
}
