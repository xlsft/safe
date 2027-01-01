package engine

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestSchedulerApprovalReopens(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		var held string
		start := time.Now()
		approved, online := false, false
		opts := Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				if held == "" {
					held = q.Run
				}
				if q.Run != held {
					if online {
						return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
					}
					return repo.Snapshot{}, ErrParentOffline
				}
				s := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: start}
				if approved {
					s.Completed = time.Now().Add(-time.Second)
					return s, nil
				}
				return s, ErrHeld
			},
		}
		a, e := Open(t.Context(), c, opts)
		must(t, e)
		serveFor(t, a, 70*time.Second)
		must(t, a.Close())
		if len(events) != 2 || events[0] != "held" || events[1] != "expired" {
			t.Fatal(events)
		}
		time.Sleep(65 * time.Minute)
		approved = true
		a, e = Open(t.Context(), c, opts)
		must(t, e)
		defer a.Close()
		serveFor(t, a, 2*time.Second)
		saved, e := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
		must(t, e)
		if len(events) != 2 || !saved.Alert || !saved.Missed.Equal(start.Add(time.Hour)) || saved.Due.IsZero() {
			t.Fatal(events, saved)
		}
		online = true
		serveFor(t, a, 2*time.Second)
		if len(events) != 4 || events[2] != "completed" || events[3] != "recovered" {
			t.Fatal(events)
		}
	})
}
