package network

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestNetReviewRepeatedNotification(t *testing.T) {
	vault, client, cfg, log := commandPair(t)
	job, e := vault.queue("", Request{Source: "web/system"})
	must(t, e)
	scratch := cfg.Runtime.State + "/.safe-scratch"
	var events []event.Event
	app, e := engine.Open(t.Context(), cfg, engine.Options{
		AllowHooks: true,
		OnEvent:    func(ev event.Event) { events = append(events, ev) },
		Forward: func(ctx context.Context, q engine.Offer, send engine.Capture) (repo.Snapshot, error) {
			snap, err := client.Forward(ctx, q, send)
			if !q.Probe {
				// Keep the journal readable but make state.Write reject its staging area.
				must(t, os.Chmod(scratch, 0755))
			}
			return snap, err
		},
	})
	must(t, e)
	defer app.Close()
	sender := hub{app: app}
	for range 3 {
		err := sender.step(t.Context(), client)
		if err == nil || !strings.Contains(err.Error(), "private scratch directory") {
			t.Fatal(err)
		}
	}
	if len(events) != 0 {
		t.Errorf("reported before persisting result: %v", events)
	}
	must(t, os.Chmod(scratch, 0700))
	must(t, sender.step(t.Context(), client))
	b, e := os.ReadFile(log)
	must(t, e)
	if string(b) != "before\nafter\n" || len(events) != 1 || events[0].Kind != "completed" || events[0].Run != job.ID {
		t.Errorf("hooks %q, events %v", b, events)
	}
	w := httptest.NewRecorder()
	app.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `safe_backup_runs_total{source="system",result="completed"} 1`+"\n") {
		t.Fatal(w.Body.String())
	}
}
