package engine

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestReviewReceiptSurvivesScheduleRevision(t *testing.T) {
	for _, decision := range []string{"approved", "rejected"} {
		t.Run(decision, func(t *testing.T) {
			c := senderSchedule(t, "24h")
			synctest.Test(t, func(t *testing.T) {
				var events []string
				var held string
				revised := false
				probes := 0
				opts := Options{
					Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}
						if !revised {
							held = q.Run
							return snap, ErrHeld
						}
						probes++
						if !q.Probe || q.Run != held {
							t.Errorf("expected receipt lookup for %s, got %+v", held, q)
							return repo.Snapshot{}, repo.ErrMissing
						}
						if decision == "rejected" {
							return repo.Snapshot{}, repo.ErrRejected
						}
						return snap, nil
					},
					OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
				}
				a, err := Open(t.Context(), c, opts)
				must(t, err)
				serveFor(t, a, 65*time.Second)
				must(t, a.Close())
				revised = true
				src := c.Sources["system"]
				src.Schedule = config.Schedule{Cron: "0 4 * * *"}
				c.Sources["system"] = src
				a, err = Open(t.Context(), c, opts)
				must(t, err)
				serveFor(t, a, 5*time.Second)
				must(t, a.Close())
				tick, err := schedule.Load(c, "run-system", src.Schedule, time.Now())
				must(t, err)
				want := "held,expired"
				if decision == "approved" {
					want += ",recovered"
				}
				if probes != 1 || tick.Alert != (decision == "rejected") || tick.ReviewRun != "" ||
					strings.Join(events, ",") != want {
					t.Fatal(probes, tick, events)
				}
			})
		})
	}
}
