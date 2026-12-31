package network

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestHeldReplyAtSender(t *testing.T) {
	run := repo.Nonce()
	held := &repo.Snapshot{ID: strings.Repeat("a", 64), Root: repo.Root{Run: repo.Nonce(), Bytes: 4}, LogicalBytes: 8, Reason: "min_size"}
	replay := *held
	replay.Run = run
	for _, tc := range []struct {
		name     string
		snapshot *repo.Snapshot
	}{
		{"with receipt", held},
		{"legacy parent", nil},
		{"replay", &replay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := plan(t, "node: {name: web, network: demo, parent: vault}\nsources:\n  system:\n    server: {local: true, root: "+t.TempDir()+"}\n    to: {parent: backup}\n    schedule: {every: 1h}\n")
			client := &Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: fixture(func(r *http.Request) (*http.Response, error) {
				// An existing hold is returned before the ready frame.
				r.Body.Close()
				w := httptest.NewRecorder()
				respond(w, Reply{Snapshot: tc.snapshot}, engine.ErrHeld)
				return w.Result(), nil
			})}}
			var ev event.Event
			app, err := engine.Open(t.Context(), cfg, engine.Options{Forward: client.Forward, OnEvent: func(v event.Event) { ev = v }})
			must(t, err)
			defer app.Close()
			got, err := app.RunOccurrence(t.Context(), "system", run)
			if tc.snapshot == &replay {
				if !errors.Is(err, engine.ErrHeld) || got != replay || ev.Kind != "" {
					t.Fatalf("replayed hold: snapshot=%+v event=%+v err=%v", got, ev, err)
				}
				return
			}
			if !errors.Is(err, engine.ErrHeld) || ev.Kind != "held" || ev.Run != run {
				t.Fatalf("event=%+v err=%v", ev, err)
			}
			if tc.snapshot != nil && (got != *held || ev.Reason != held.Reason || ev.Bytes != held.LogicalSize()) {
				t.Errorf("snapshot=%+v event=%+v", got, ev)
			}
			w := httptest.NewRecorder()
			app.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			metrics := w.Body.String()
			if !strings.Contains(metrics, `safe_backup_runs_total{source="system",result="held"} 1`) || strings.Contains(metrics, `result="failed"`) || strings.Contains(metrics, "last_success_timestamp") {
				t.Error(metrics)
			}
		})
	}
}

func TestFailedReplyRedactsSnapshot(t *testing.T) {
	for _, err := range []error{repo.ErrCorrupt, denied, errors.Join(denied, engine.ErrHeld)} {
		w := httptest.NewRecorder()
		respond(w, Reply{Snapshot: &repo.Snapshot{ID: "private"}, Token: "private"}, err)
		var reply Reply
		must(t, json.Unmarshal(w.Body.Bytes(), &reply))
		if reply.Error == "" || reply.Snapshot != nil || reply.Token != "" {
			t.Fatalf("unexpected error reply: %+v", reply)
		}
	}
}
