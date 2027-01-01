package network

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestScheduleRedirectBeforeFirstAdmission(t *testing.T) {
	vault, client, c, log := commandPair(t)
	serve := func(app *engine.App) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		must(t, app.Serve(ctx))
	}
	var first engine.Offer
	sender, err := engine.Open(t.Context(), c, engine.Options{
		AllowHooks: true,
		Forward: func(_ context.Context, q engine.Offer, _ engine.Capture) (repo.Snapshot, error) {
			first = q
			return repo.Snapshot{}, engine.ErrParentOffline
		},
	})
	must(t, err)
	serve(sender)
	must(t, sender.Close())

	fallback := vault.app.Config().Stores["archive"]
	fallback.S3.Prefix = "other/"
	c.Stores = map[string]config.Store{"fallback": fallback}
	src := c.Sources["system"]
	src.Parent, src.To = "", "fallback"
	c.Sources["system"] = src
	probes := 0
	sender, err = engine.Open(t.Context(), c, engine.Options{
		AllowHooks: true,
		Forward: func(ctx context.Context, q engine.Offer, send engine.Capture) (repo.Snapshot, error) {
			probes++
			if !q.Probe || send != nil || q.Target != first.Target || q.Run != first.Run {
				t.Error("expected read-only lookup on original route", q)
			}
			return client.Forward(ctx, q, send)
		},
	})
	must(t, err)
	defer sender.Close()
	must(t, sender.Init(t.Context(), "fallback"))
	serve(sender)
	tick, err := schedule.Load(c, "run-system", src.Schedule, time.Now())
	must(t, err)
	if probes != 1 || tick.Unconfirmed || !tick.Due.IsZero() || tick.LastAttempt != first.Run {
		t.Fatalf("old occurrence unresolved: probes=%d tick=%+v", probes, tick)
	}
	policy := filepath.Join(vault.app.Config().Runtime.State, "received", "web.system.json")
	if _, err = os.Stat(policy); !os.IsNotExist(err) {
		t.Fatal("probe established a receiver binding", err)
	}

	// A dangling policy is not an unbound source.
	must(t, os.MkdirAll(filepath.Dir(policy), 0700))
	must(t, os.Symlink("gone", policy))
	first.Probe = true
	if _, err = client.Forward(t.Context(), first, nil); !errors.Is(err, engine.ErrUnconfirmed) {
		t.Fatal("invalid binding treated as absent", err)
	}

	// Make the next interval due without waiting a day.
	tick.Next = time.Now()
	must(t, tick.Save(c))
	serve(sender)
	rows, err := sender.Snapshots(t.Context(), "fallback", false)
	must(t, err)
	hooks, err := os.ReadFile(log)
	must(t, err)
	if len(rows) != 1 || rows[0].Run == first.Run || string(hooks) != "before\nafter\n" {
		t.Fatal("expected a single fresh capture", rows, string(hooks))
	}
}

func TestUnboundProbeRequiresEmptySource(t *testing.T) {
	vault, client, c, _ := commandPair(t)
	var offer engine.Offer
	sender, err := engine.Open(t.Context(), c, engine.Options{
		AllowHooks: true,
		Forward: func(ctx context.Context, q engine.Offer, send engine.Capture) (repo.Snapshot, error) {
			offer = q
			return client.Forward(ctx, q, send)
		},
	})
	must(t, err)
	defer sender.Close()
	published, err := sender.Run(t.Context(), "system")
	must(t, err)
	offer.Probe = true
	snap, err := vault.app.Receive(t.Context(), "web", "other", offer, nil)
	if err == nil || errors.Is(err, repo.ErrMissing) || snap.ID != "" {
		t.Fatal("changed owner accepted", snap, err)
	}
	// Lost receiver state cannot authorize reads or establish absence.
	policy := filepath.Join(vault.app.Config().Runtime.State, "received", "web.system.json")
	must(t, os.Remove(policy))
	for _, run := range []string{published.Run, repo.Nonce(), repo.Nonce() + repo.Nonce()} {
		snap, err := sender.Probe(t.Context(), "system", run)
		if !errors.Is(err, engine.ErrUnconfirmed) || errors.Is(err, repo.ErrMissing) || snap.ID != "" {
			t.Fatal("unbound source with existing history", snap, err)
		}
	}
}
