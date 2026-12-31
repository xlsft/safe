package network

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/state"
)

func TestQueueAfterStartupCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := plan(t, "node: {name: web, network: demo, parent: vault}\nsources:\n  system:\n    server: {local: true, root: "+t.TempDir()+", hooks: {after: [/usr/bin/true]}}\n    to: {parent: backup}\n    schedule: {cron: '0 0 1 1 *'}\n")
	id := repo.Nonce()
	var ack string
	busy := true
	c := &Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		reply := Reply{ID: id, Path: "system"}
		if q.Selector != "" {
			ack = q.Result
		}
		raw, err := json.Marshal(reply)
		must(t, err)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})}}
	a, err := engine.Open(ctx, cfg, engine.Options{AllowHooks: true, Forward: func(_ context.Context, q engine.Offer, _ engine.Capture) (repo.Snapshot, error) {
		if q.Run != id {
			t.Fatal(q.Run)
		}
		if busy {
			w := httptest.NewRecorder()
			respond(w, Reply{}, state.ErrBusy)
			var out Reply
			must(t, json.Unmarshal(w.Body.Bytes(), &out))
			_, err := check(out, nil)
			return repo.Snapshot{}, err
		}
		return repo.Snapshot{}, nil
	}})
	must(t, err)
	defer a.Close()
	journal := cfg.Runtime.State + "/cleanup-system.json"
	raw, err := json.Marshal(cfg.Sources["system"].Server)
	must(t, err)
	must(t, state.Write(cfg, journal, raw, true))
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- engine.ServeWithReady(ctx, a, ready) }()
	defer func() { cancel(); must(t, <-done) }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cleanup still pending at readiness")
	}
	h := hub{app: a}
	unlock, err := state.Lock(cfg.Runtime.State, "run-system", true)
	must(t, err)
	must(t, h.step(ctx, c))
	unlock()
	if ack != "" {
		t.Fatal("local lock acknowledged", ack)
	}
	must(t, h.step(ctx, c))
	if ack != "" {
		t.Fatal("remote lock acknowledged", ack)
	}
	busy = false
	must(t, h.step(ctx, c))
	if ack != "completed" {
		t.Fatal(ack)
	}
}
