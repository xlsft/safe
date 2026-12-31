package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/state"
)

func TestProbeOnlyReadsOwnedReceipt(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	run := repo.Nonce()
	_, err := f.Probe(ctx, "web", "bad")
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	_, err = f.Probe(ctx, "web", run)
	if !errors.Is(err, repo.ErrMissing) {
		t.Fatal(err)
	}
	s := c.Sources["web"]
	s.Parent, s.To = "backup", ""
	c.Sources["web"] = s
	c.Receive = map[string]config.Receiver{"backup": {To: "archive", Allow: []string{"gitlab/web"}}}
	parent := &App{cfg: c, life: ctx, available: make(chan struct{}, 1)}
	var events []event.Event
	f.opts.OnEvent = func(e event.Event) { events = append(events, e) }
	f.opts.Forward = func(ctx context.Context, q Offer, send Capture) (repo.Snapshot, error) {
		return parent.Receive(ctx, "gitlab", "device", q, send)
	}
	_, err = f.ResolveOccurrence(ctx, "web", run)
	if !errors.Is(err, ErrUnconfirmed) || len(events) != 0 {
		t.Fatal(err, events)
	}
	if _, err := os.Stat(policyPath(c, "gitlab.web")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	snap, err := f.RunOccurrence(ctx, "web", run)
	must(t, err)
	replay, err := f.RunOccurrence(ctx, "web", run)
	must(t, err)
	if replay.ID != snap.ID || len(events) != 1 || !strings.Contains(metricsText(f.App), `safe_backup_runs_total{source="web",result="completed"} 1`) {
		t.Fatal(replay, events, metricsText(f.App))
	}
	unlock, err := state.Lock(c.Runtime.State, "run-gitlab.web", true)
	must(t, err)
	_, err = f.Probe(ctx, "web", run)
	unlock()
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	actual, err := f.Probe(ctx, "web", run)
	must(t, err)
	if actual.ID != snap.ID || len(events) != 1 {
		t.Fatal(actual, events)
	}
	_, err = f.Probe(ctx, "web", repo.Nonce())
	if !errors.Is(err, repo.ErrMissing) {
		t.Fatal(err)
	}
	f.opts.Forward = func(context.Context, Offer, Capture) (repo.Snapshot, error) { return snap, nil }
	_, err = f.ResolveOccurrence(ctx, "web", repo.Nonce())
	if !errors.Is(err, ErrUnconfirmed) || len(events) != 1 {
		t.Fatal(err, events)
	}
}

func TestProbeCannotInferFailureFromUnavailableStore(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	run := repo.Nonce()
	check := func(ctx context.Context) {
		t.Helper()
		if _, err := f.ResolveOccurrence(ctx, "web", run); !errors.Is(err, ErrUnconfirmed) {
			t.Fatalf("unavailable lookup reported a terminal result: %v", err)
		}
		if strings.Contains(metricsText(f.App), "safe_backup_runs_total") {
			t.Fatal(metricsText(f.App))
		}
	}
	f.available <- struct{}{}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	check(cancelled)
	<-f.available
	unlock, err := state.Lock(c.Runtime.State, "store-archive", true)
	must(t, err)
	check(t.Context())
	unlock()
	f.deny("GET", "store.json")
	check(t.Context())
	s := c.Sources["web"]
	s.To, s.Parent = "", "backup"
	c.Sources["web"] = s
	check(t.Context())
}
