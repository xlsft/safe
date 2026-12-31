package network

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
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

// Read the final frame to completion on the wire but hide it from the sender.
type droppedReply struct {
	io.ReadCloser
	ready bool
}

func (r *droppedReply) Read(p []byte) (int, error) {
	if r.ready {
		_, _ = io.Copy(io.Discard, r.ReadCloser)
		return 0, io.ErrUnexpectedEOF
	}
	n, e := r.ReadCloser.Read(p)
	r.ready = true
	return n, e
}

func TestLostUploadReplyProbe(t *testing.T) {
	_, client, cfg, log := commandPair(t)
	original := client.http.Transport
	client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		res, e := original.RoundTrip(r)
		if e == nil && q.Action == "upload" {
			res.Body = &droppedReply{ReadCloser: res.Body}
		}
		return res, e
	})
	app, e := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: client.Forward})
	must(t, e)
	defer app.Close()
	id := repo.Nonce()
	_, e = app.RunOccurrence(t.Context(), "system", id)
	if !errors.Is(e, engine.ErrUnconfirmed) {
		t.Fatal("expected unconfirmed", e)
	}
	snap, e := app.Probe(t.Context(), "system", id)
	must(t, e)
	if snap.Run != id || snap.ID == "" {
		t.Fatal(snap)
	}
	_, e = app.Probe(t.Context(), "system", repo.Nonce())
	if !errors.Is(e, repo.ErrMissing) {
		t.Fatalf("missing occurrence: %v", e)
	}
	got, e := os.ReadFile(log)
	must(t, e)
	if string(got) != "before\nafter\n" {
		t.Fatalf("probe executed hooks %q", got)
	}
}

func TestProbeNeverAcceptsReady(t *testing.T) {
	for _, tc := range []struct {
		wire string
		want error
	}{
		{`{"Ready":true}`, repo.ErrCorrupt},
		{`{"Error":"unconfirmed"}`, engine.ErrUnconfirmed},
		{`{"Error":"rejected"}`, repo.ErrRejected},
		{`{"Error":"retired"}`, repo.ErrRetired},
	} {
		client := Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: fixture(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.wire))}, nil
		})}}
		_, e := client.Forward(t.Context(), engine.Offer{Probe: true}, func(server.Sink) error { t.Fatal("unexpected capture"); return nil })
		if !errors.Is(e, tc.want) {
			t.Errorf("wire %s got %v want %v", tc.wire, e, tc.want)
		}
	}
}
