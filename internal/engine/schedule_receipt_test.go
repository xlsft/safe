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

func senderSchedule(t *testing.T, interval string) *config.Config {
	t.Helper()
	c, err := config.Load("../../examples/network/gitlab.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	s := c.Sources["system"]
	s.Limits.Timeout, s.Schedule = "1m", config.Schedule{Every: interval}
	c.Sources["system"] = s
	return c
}

func serveFor(t *testing.T, a *App, duration time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), duration)
	defer cancel()
	must(t, a.Serve(ctx))
}

func TestRestartAfterPublicationCapturesLaterInterval(t *testing.T) {
	c := senderSchedule(t, "1m")
	synctest.Test(t, func(t *testing.T) {
		rule := c.Sources["system"].Schedule
		tick, err := schedule.Load(c, "run-system", rule, time.Now())
		must(t, err)
		tick.Due = tick.Next
		must(t, tick.Save(c))
		first := tick.ID()
		tick.Due = tick.Due.Add(time.Minute)
		second := tick.ID()
		old := repo.Snapshot{ID: "old", Root: repo.Root{Run: first, Bytes: 3}, Completed: time.Now()}
		time.Sleep(65 * time.Second)
		var requests, events []string
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				requests = append(requests, q.Run)
				if q.Run == first {
					return old, nil
				}
				return repo.Snapshot{Root: repo.Root{Run: q.Run, Bytes: 8}, Completed: time.Now()}, nil
			},
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind+" "+ev.Run) },
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 2*time.Second)
		if strings.Join(requests, ",") != first+","+second || strings.Join(events, ",") != "completed "+second {
			t.Fatal(requests, events)
		}
		saved, err := schedule.Load(c, "run-system", rule, time.Now())
		must(t, err)
		if !saved.Next.Equal(old.Completed.Add(2*time.Minute)) || saved.Alert || !saved.Missed.IsZero() {
			t.Fatal(saved)
		}
	})
}
