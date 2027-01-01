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

func manualForward(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
	return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
}

func TestManualBeforeDeadlineDuringOfflineRetry(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		a, err := Open(t.Context(), c, Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: func(context.Context, Offer, Capture) (repo.Snapshot, error) {
				return repo.Snapshot{}, ErrParentOffline
			},
		})
		must(t, err)
		defer a.Close()
		b, err := Open(t.Context(), c, Options{Forward: manualForward})
		must(t, err)
		defer b.Close()
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- a.Serve(ctx) }()
		time.Sleep(10 * time.Second)
		_, err = b.Run(t.Context(), "system")
		must(t, err)
		must(t, <-done)
		tick, err := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
		must(t, err)
		if len(events) != 0 || !tick.Due.Equal(start) || !tick.Next.Equal(start) ||
			!tick.AlertDue().Equal(start.Add(time.Hour)) {
			t.Fatal(tick, events)
		}
	})
}

func TestManualBeforeDeadlineDuringDowntime(t *testing.T) {
	c := senderSchedule(t, "24h")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		a, err := Open(t.Context(), c, Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: manualForward,
		})
		must(t, err)
		defer a.Close()
		start := time.Now()
		serveFor(t, a, 5*time.Second)
		time.Sleep(24 * time.Hour)
		_, err = a.Run(t.Context(), "system")
		must(t, err)
		time.Sleep(75 * time.Second)
		serveFor(t, a, 3*time.Second)
		tick, err := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
		must(t, err)
		if strings.Join(events, ",") != "completed,completed,completed" ||
			!tick.Next.Equal(start.Add(48*time.Hour)) || tick.Alert {
			t.Fatal(tick, events)
		}
	})
}
