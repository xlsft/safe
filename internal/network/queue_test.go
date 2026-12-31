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

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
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

func queueHub(t *testing.T) *hub {
	t.Helper()
	cfg := plan(t, "node: {name: vault, listen: '127.0.0.1:7543'}")
	a, err := engine.Open(t.Context(), cfg, engine.Options{})
	must(t, err)
	t.Cleanup(func() { a.Close() })
	h, err := openHub(a, nil)
	must(t, err)
	must(t, h.create("demo"))
	return h
}

func TestDeliveryUsesReloadedReceiverTimeout(t *testing.T) {
	h := queueHub(t)
	q := Request{Source: "web/system"}
	job, err := h.queue("", q)
	must(t, err)
	node := Member{Name: "web", Role: "node"}
	for _, timeout := range []string{"1m", "3h"} {
		next := *h.app.Config()
		next.Limits.Timeout = timeout
		previous := h.data.Jobs[q.Source].RunUntil
		must(t, h.app.Reload(t.Context(), &next))
		if !h.data.Jobs[q.Source].RunUntil.Equal(previous) {
			t.Fatal("reload changed an existing deadline")
		}
		duration, err := time.ParseDuration(timeout)
		must(t, err)
		window := duration + 15*time.Minute
		earliest := time.Now().Add(window)
		reply, err := h.poll(node, Request{})
		must(t, err)
		deadline := h.data.Jobs[q.Source].RunUntil
		if reply.ID != job.ID || reply.Lease != window || deadline.Before(earliest) || deadline.After(time.Now().Add(window)) {
			t.Fatalf("delivery %s got deadline %v, want %s window for %s", reply.ID, deadline, window, job.ID)
		}
	}
}

func TestExpiredIssuerAllowsAdminHandoff(t *testing.T) {
	h := queueHub(t)
	q := Request{Source: "web/system"}
	issuer := Member{Role: "user", On: q.Source, Allow: []string{"run"}, Until: time.Now().Add(time.Hour)}
	h.data.Members["ops"] = issuer
	old, err := h.queue("ops", q)
	must(t, err)
	again, err := h.queue("", q)
	must(t, err)
	if again.ID != old.ID {
		t.Fatal("duplicate pending run")
	}
	issuer.Until = time.Now().Add(-time.Second)
	h.data.Members["ops"] = issuer
	node := Member{Name: "web", Role: "node"}
	absent, err := h.poll(node, Request{})
	must(t, err)
	if absent.ID != "" || h.data.job(q.Source).Result != "expired" {
		t.Fatal("still authorized")
	}
	fresh, err := h.queue("", q)
	must(t, err)
	if fresh.ID == old.ID {
		t.Fatal("reused expired authority")
	}
	_, err = h.poll(node, Request{Source: "system", Selector: old.ID, Result: "failed"})
	must(t, err)
	next, err := h.poll(node, Request{})
	must(t, err)
	if next.ID != fresh.ID {
		t.Fatal("admin job not delivered")
	}
}

func TestLongRunSurvivesQueueDeadlineAndRestart(t *testing.T) {
	h := queueHub(t)
	path := h.path
	q := Request{Source: "web/system"}
	job, err := h.queue("", q)
	must(t, err)
	node := Member{Name: "web", Role: "node"}
	first := h.data.Jobs[q.Source]
	first.Expires = time.Now().Add(time.Minute)
	h.data.Jobs[q.Source] = first
	next, err := h.poll(node, Request{})
	must(t, err)
	if next.ID != job.ID {
		t.Fatal("missing delivery")
	}
	h.registryFile, err = openRegistry(path)
	must(t, err)
	issued := h.data.Jobs[q.Source]
	if time.Until(issued.RunUntil) < 3*time.Hour {
		t.Fatal("lost execution deadline")
	}
	issued.Expires = time.Now().Add(-time.Minute)
	h.data.Jobs[q.Source] = issued
	again, err := h.queue("", q)
	must(t, err)
	if again.ID != job.ID {
		t.Fatal("duplicated running command")
	}
	ack := Request{Source: "system", Selector: job.ID, Result: "invalid"}
	_, err = h.poll(node, ack)
	reject(t, err)
	ack.Result = "completed"
	_, err = h.poll(node, ack)
	must(t, err)
	ack.Result = "failed"
	_, err = h.poll(node, ack)
	must(t, err)
	if h.data.Jobs[q.Source].Result != "completed" {
		t.Fatal("lost late completion")
	}
	_, err = h.queue("", q)
	must(t, err)
	h.path = path + "/bad"
	next, err = h.poll(node, Request{})
	reject(t, err)
	if next.ID != "" {
		t.Fatal("delivered without durable registry")
	}
}

func TestLostPublicationResponseReplaysWithoutCapture(t *testing.T) {
	cfg := plan(t, "node: {name: web, network: demo, parent: vault}\nsources:\n  system:\n    server: {local: true, root: "+t.TempDir()+"}\n    to: {parent: backup}\n    schedule: {every: 1h}\n")
	id := repo.Nonce()
	ack := ""
	uploads, captures := 0, 0
	c := &Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		reply := Reply{ID: id, Path: "system"}
		if q.Action == "poll" {
			ack = q.Result
		} else {
			uploads++
			if q.Offer.Run != id {
				t.Fatal("changed occurrence")
			}
			if uploads == 1 {
				reply = Reply{Ready: true}
				go func() { io.Copy(io.Discard, r.Body); r.Body.Close() }()
			} else {
				r.Body.Close()
				reply = Reply{Snapshot: &repo.Snapshot{ID: "published", Root: repo.Root{Run: id}}}
			}
		}
		raw, err := json.Marshal(reply)
		must(t, err)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})}}
	var events []event.Event
	a, err := engine.Open(t.Context(), cfg, engine.Options{
		OnEvent: func(v event.Event) { events = append(events, v) },
		Forward: func(ctx context.Context, q engine.Offer, send engine.Capture) (repo.Snapshot, error) {
			return c.Forward(ctx, q, func(add server.Sink) error { captures++; return send(add) })
		},
	})
	must(t, err)
	defer a.Close()
	h := hub{app: a}
	must(t, h.step(t.Context(), c))
	metrics := func() string {
		w := httptest.NewRecorder()
		a.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	if ack != "" || len(events) != 0 || strings.Contains(metrics(), "safe_backup_runs_total") {
		t.Fatalf("reported unknown outcome: ack=%q events=%v metrics=%s", ack, events, metrics())
	}
	must(t, h.step(t.Context(), c))
	if ack != "completed" || uploads != 2 || captures != 1 {
		t.Fatal(ack, uploads, captures)
	}
	if len(events) != 1 || events[0].Run != id || events[0].Kind != "completed" ||
		!strings.Contains(metrics(), `safe_backup_runs_total{source="system",result="completed"} 1`) {
		t.Fatalf("incorrect replay outcome: events=%v metrics=%s", events, metrics())
	}
}
