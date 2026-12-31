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

func TestUnconfirmedScheduleSurvivesRestartWithoutCapture(t *testing.T) {
	c := senderSchedule(t, "24h")
	synctest.Test(t, func(t *testing.T) {
		rule := c.Sources["system"].Schedule
		tick, err := schedule.Load(c, "run-system", rule, time.Now().Add(-58*time.Second))
		must(t, err)
		tick.Due = tick.Next
		run := tick.ID()
		confirmed := repo.Snapshot{ID: "published", Root: repo.Root{Run: run}, Completed: time.Now()}
		var events []string
		var captures, probes int
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				if q.Run != run {
					t.Error("changed Run ID")
				}
				if !q.Probe {
					captures++
					return repo.Snapshot{}, ErrUnconfirmed
				}
				probes++
				if probes == 1 {
					return repo.Snapshot{}, ErrParentOffline
				}
				return confirmed, nil
			},
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind+" "+ev.Run) },
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 4*time.Second)
		saved, err := schedule.Load(c, "run-system", rule, time.Now())
		must(t, err)
		if !saved.Unconfirmed || saved.ID() != run || saved.Alert || !saved.Missed.IsZero() || len(events) > 0 {
			t.Fatal(saved, events)
		}
		serveFor(t, a, 2*time.Second)
		saved, err = schedule.Load(c, "run-system", rule, time.Now())
		must(t, err)
		if saved.Unconfirmed || !saved.Due.IsZero() || saved.Alert || !saved.Missed.IsZero() || !saved.Next.Equal(tick.Next.Add(24*time.Hour)) {
			t.Fatal(saved)
		}
		if captures != 1 || probes != 2 || strings.Join(events, ",") != "completed "+run || !strings.Contains(metricsText(a), `safe_backup_runs_total{source="system",result="completed"} 1`) {
			t.Fatal(captures, probes, events, metricsText(a))
		}
	})
}
