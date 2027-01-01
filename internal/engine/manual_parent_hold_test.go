package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
	"github.com/xlsft/safe/internal/state"
)

func TestManualParentHoldChecksOriginalOffer(t *testing.T) {
	for _, mode := range []string{"direct", "reconciled", "legacy", "rejected", "moved"} {
		t.Run(mode, func(t *testing.T) {
			c := senderSchedule(t, "24h")
			synctest.Test(t, func(t *testing.T) {
				src := c.Sources["system"]
				due := time.Now().Add(-2 * time.Minute)
				tick, err := schedule.Load(c, "run-system", src.Schedule, due)
				must(t, err)
				tick.Missed, tick.Alert, tick.LastAttempt = due, true, "failed"
				must(t, tick.Advance(src.Schedule, time.Now()))
				must(t, tick.Save(c))
				held := repo.Snapshot{Root: repo.Root{Run: repo.Nonce()}, ID: "original", Reason: "guard", Completed: time.Now()}
				admitting := true
				probes := 0
				var events []string
				opts := Options{OnEvent: func(e event.Event) { events = append(events, e.Kind) }, Forward: func(_ context.Context, q Offer, capture Capture) (repo.Snapshot, error) {
					if admitting {
						held.Run = q.Run
						return held, ErrHeld
					}
					if capture != nil || !q.Probe || q.Run != held.Run || q.Guard != src.Guard || q.Target != src.Parent {
						t.Errorf("unexpected probe %+v", q)
						return repo.Snapshot{}, ErrUnconfirmed
					}
					probes++
					switch probes {
					case 1:
						return repo.Snapshot{}, ErrParentOffline
					case 2:
						return held, ErrHeld
					case 3:
						other := held
						other.Run = repo.Nonce()
						return other, nil
					}
					if mode == "rejected" {
						return held, repo.ErrRejected
					}
					approved := held
					approved.Reason = ""
					approved.Completed = time.Now()
					return approved, nil
				}}
				a, err := Open(t.Context(), c, opts)
				must(t, err)
				ctx, publish := DeferCommandResult(t.Context())
				switch mode {
				case "legacy":
					_, err = a.ResolveOccurrence(ctx, "system", held.Run)
				case "reconciled":
					err = ResolveCommand(ctx, a, offer("system", held.Run, src))
				default:
					_, err = a.Run(t.Context(), "system")
				}
				if !errors.Is(err, ErrHeld) {
					t.Fatal(err)
				}
				publish()
				must(t, a.Close())
				admitting = false
				changed := src
				changed.Guard.MinSize = "65536B"
				c.Sources["system"] = changed
				if mode == "moved" {
					c.Node.Parent = "different"
				}
				a, err = Open(t.Context(), c, opts)
				must(t, err)
				defer a.Close()
				serveFor(t, a, 150*time.Second)
				tick, err = schedule.Load(c, "run-system", src.Schedule, time.Now())
				must(t, err)
				expected := "recovered"
				count := 4
				if mode == "moved" {
					count = 0
				}
				if mode == "moved" || mode == "rejected" {
					expected = ""
				}
				if mode == "legacy" || mode == "reconciled" {
					expected = "held,recovered"
				}
				if probes != count || strings.Join(events, ",") != expected || tick.Alert != (expected == "") {
					t.Fatal(tick, events, probes)
				}
			})
		})
	}
}

func TestManualHoldRetryPreservesNewerCandidate(t *testing.T) {
	c := senderSchedule(t, "24h")
	name := "system"
	q := offer(name, repo.Nonce(), c.Sources[name])
	now := time.Now()
	snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, ID: "one", Completed: now.Add(-2 * time.Minute)}
	recordParentManual(c, q, snap, ErrHeld)
	h, ok := pendingManual(c, name)
	if !ok {
		t.Fatal("missing hold")
	}
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	a.probeManual(t.Context(), c, h)
	a.opts.Forward = func(context.Context, Offer, Capture) (repo.Snapshot, error) {
		approved := snap
		approved.Completed = now
		return approved, nil
	}
	release, err := state.Lock(c.Runtime.State, "run-"+name, true)
	must(t, err)
	a.probeManual(t.Context(), c, h)
	release()
	if _, _, ok := readManual(c, name); ok {
		t.Fatal("published while busy")
	}
	newer := q
	newer.Run = repo.Nonce()
	candidate := repo.Snapshot{Root: repo.Root{Run: newer.Run}, ID: "two", Completed: now.Add(-time.Minute)}
	c.Limits.Disk.Max = "1B"
	recordParentManual(c, newer, candidate, ErrHeld)
	a.probeManual(t.Context(), c, h)
	if got, ok := pendingManual(c, name); !ok || got.Run != h.Run {
		t.Fatal(got)
	}
	c.Limits.Disk.Max = "1MiB"
	recordParentManual(c, newer, candidate, ErrHeld)
	recordParentManual(c, q, snap, ErrHeld)
	a.probeManual(t.Context(), c, h)
	if got, ok := pendingManual(c, name); !ok || got.Run != newer.Run {
		t.Fatal(got)
	}
	if _, _, ok := readManual(c, name); ok {
		t.Fatal("published stale approval")
	}
}

func TestManualHoldDuringOfflineBackoff(t *testing.T) {
	c := senderSchedule(t, "24h")
	synctest.Test(t, func(t *testing.T) {
		s := c.Sources["system"]
		start := time.Now()
		tick, err := schedule.Load(c, "run-system", s.Schedule, start)
		must(t, err)
		q := offer("system", repo.Nonce(), s)
		snap := repo.Snapshot{ID: "one", Root: repo.Root{Run: q.Run}, Completed: start}
		recordParentManual(c, q, snap, ErrHeld)
		time.Sleep(10 * time.Second)
		a, err := Open(t.Context(), c, Options{Forward: func(_ context.Context, req Offer, _ Capture) (repo.Snapshot, error) {
			if !req.Probe {
				return repo.Snapshot{}, ErrParentOffline
			}
			snap.Completed = time.Now()
			return snap, nil
		}})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 65*time.Second)
		tick, err = schedule.Load(c, tick.Key, s.Schedule, time.Now())
		must(t, err)
		if tick.Alert || !tick.Due.Equal(start) || !tick.BeforeCapture || !tick.AlertDue().Equal(start.Add(24*time.Hour)) {
			t.Fatal(tick)
		}
	})
}

func TestManualHoldApprovalJustBeforeDeadline(t *testing.T) {
	c := senderSchedule(t, "24h")
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		s := c.Sources["system"]
		due := now.Add(-58 * time.Second)
		tick, err := schedule.Load(c, "run-system", s.Schedule, due)
		must(t, err)
		tick.Missed, tick.LastAttempt = due, "failed"
		must(t, tick.Advance(s.Schedule, now))
		must(t, tick.Save(c))
		q := offer("system", repo.Nonce(), s)
		snap := repo.Snapshot{ID: "one", Root: repo.Root{Run: q.Run}, Completed: now}
		recordParentManual(c, q, snap, ErrHeld)
		var events []string
		opts := Options{OnEvent: func(e event.Event) { events = append(events, e.Kind) }}
		opts.Forward = func(_ context.Context, req Offer, _ Capture) (repo.Snapshot, error) {
			if time.Since(now) < time.Second {
				return snap, ErrHeld
			}
			snap.Completed = now.Add(time.Second)
			return snap, nil
		}
		a, err := Open(t.Context(), c, opts)
		must(t, err)
		defer a.Close()
		serveFor(t, a, 8*time.Second)
		tick, err = schedule.Load(c, tick.Key, s.Schedule, time.Now())
		must(t, err)
		if len(events) != 0 || !tick.Missed.IsZero() {
			t.Fatal(tick, events)
		}
	})
}
