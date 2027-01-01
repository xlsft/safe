package engine

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestFirstReviewRespectsQueuedBackup(t *testing.T) {
	for _, delay := range []time.Duration{0, 10 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			c := senderSchedule(t, "24h")
			c.Limits.Concurrency = 1
			c.Sources["alpha"] = c.Sources["system"]
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var order, events []string
				a, err := Open(t.Context(), c, Options{
					OnEvent: func(ev event.Event) {
						if ev.Source == "system" {
							events = append(events, ev.Kind)
						}
					},
					Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						if q.Probe {
							order = append(order, "probe "+q.Source)
							time.Sleep(55 * time.Second)
							return repo.Snapshot{}, ErrParentOffline
						}
						order = append(order, q.Source)
						if q.Source == "alpha" {
							time.Sleep(delay)
							return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, ErrHeld
						}
						if got := time.Since(start); got != delay {
							t.Errorf("backup started after %v, want %v", got, delay)
						}
						return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
					},
				})
				must(t, err)
				defer a.Close()
				serveFor(t, a, delay+58*time.Second)
				if !slices.Equal(order, []string{"alpha", "system", "probe alpha"}) ||
					!slices.Equal(events, []string{"completed"}) {
					t.Fatalf("order %v, system events %v", order, events)
				}
			})
		})
	}
}
