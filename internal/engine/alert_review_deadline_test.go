package engine

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestOfflineReviewCannotMaskLaterDeadline(t *testing.T) {
	c := senderSchedule(t, "1m")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var events []string
		var held, later string
		online := false
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}
				if held == "" {
					held = q.Run
					return snap, ErrHeld
				}
				if !q.Probe {
					if later == "" {
						later = q.Run
					}
					if q.Run == held || q.Run != later {
						t.Errorf("unexpected retry for %s", q.Run)
					}
				}
				if !online {
					return repo.Snapshot{}, ErrParentOffline
				}
				return snap, nil
			},
			OnEvent: func(ev event.Event) {
				if ev.Kind == "expired" && time.Since(start) != 121*time.Second {
					t.Errorf("expired at %v", time.Since(start))
				}
				events = append(events, ev.Kind)
			},
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 245*time.Second)
		tick, err := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
		must(t, err)
		if !tick.Alert || !tick.Missed.Equal(start.Add(time.Minute)) || tick.ID() != later ||
			strings.Join(events, ",") != "held,expired" {
			t.Fatal(tick, events)
		}
		online = true
		serveFor(t, a, 2*time.Second)
		if strings.Join(events, ",") != "held,expired,completed,recovered" {
			t.Fatal(events)
		}
	})
}

func TestLateReviewReplyCannotRecoverLaterMiss(t *testing.T) {
	c := senderSchedule(t, "1m")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		start := time.Now()
		var held string
		approved := false
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}
				if held == "" {
					held = q.Run
					return snap, ErrHeld
				}
				if q.Probe && !time.Now().Before(start.Add(time.Minute)) {
					// The reply for the first occurrence arrives after the
					// deadline of the second, which never started.
					time.Sleep(62 * time.Second)
					snap.Completed = time.Now()
					approved = true
					return snap, nil
				}
				return repo.Snapshot{}, ErrParentOffline
			},
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 125*time.Second)
		if !approved || strings.Join(events, ",") != "held,expired" {
			t.Fatal(approved, events)
		}
	})
}
