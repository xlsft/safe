package engine

import (
	"context"
	"os"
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
					// The publication preceded the deadline but the dropped reply did not.
					time.Sleep(3 * time.Second)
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

func TestScheduledReviewFromAnotherApp(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	src := c.Sources["web"]
	src.Limits.Timeout = "1m"
	c.Sources["web"] = src
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("a"), 0600))
	tick, err := schedule.Load(c, "run-web", src.Schedule, time.Now().UTC().Add(-54*time.Second))
	must(t, err)
	var events []string
	f.opts.OnEvent = func(ev event.Event) { events = append(events, ev.Kind) }
	serveFor(t, f.App, 2*time.Second)
	saved, err := schedule.Load(c, "run-web", src.Schedule, time.Now())
	must(t, err)
	tick.Due = tick.Next
	if saved.ReviewRun != tick.ID() || saved.LastAttempt != tick.ID() || saved.Missed.IsZero() {
		t.Fatal(saved, events)
	}
	reviewer, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer reviewer.Close()
	holds, err := reviewer.Snapshots(t.Context(), "archive", true)
	must(t, err)
	if len(holds) != 1 {
		t.Fatal(holds)
	}
	must(t, reviewer.Review(t.Context(), "web", holds[0].ID, true))
	deadline := tick.Next.Add(time.Minute)
	if time.Now().After(deadline) {
		t.Fatal("test approval missed deadline")
	}
	serveFor(t, f.App, time.Until(deadline.Add(2*time.Second)))
	saved, err = schedule.Load(c, "run-web", src.Schedule, time.Now())
	must(t, err)
	if saved.Alert || !saved.Missed.IsZero() || saved.ReviewRun != "" || saved.LastAttempt != "" || strings.Join(events, ",") != "held" {
		t.Fatal(saved, events)
	}
	if text := metricsText(f.App); !strings.Contains(text, `safe_holds{source="web"} 0`) || !strings.Contains(text, `safe_snapshots{source="web"} 1`) {
		t.Fatal(text)
	}
}

func TestReviewOnlyClosesMatchingMiss(t *testing.T) {
	c := senderSchedule(t, "1h")
	var events []string
	a, err := Open(t.Context(), c, Options{OnEvent: func(ev event.Event) { events = append(events, ev.Kind) }})
	must(t, err)
	defer a.Close()
	tick := schedule.Tick{Key: "run-system", Next: time.Now().Add(time.Hour), Missed: time.Now().Add(-2 * time.Minute), LastAttempt: "new", ReviewRun: "old"}
	old := repo.Snapshot{Root: repo.Root{Run: "old"}, Completed: time.Now()}
	if a.reviewResult(c, &tick, old, ErrUnconfirmed).IsZero() || tick.ReviewRun == "" {
		t.Fatal(tick)
	}
	if a.reviewResult(c, &tick, old, ErrHeld).IsZero() || !tick.Alert {
		t.Fatal(tick)
	}
	a.reviewResult(c, &tick, old, nil)
	if !tick.Alert || tick.Missed.IsZero() || tick.ReviewRun != "" || strings.Join(events, ",") != "expired" {
		t.Fatal(tick, events)
	}
	tick.ReviewRun = "new"
	old.Run = "new"
	a.reviewResult(c, &tick, old, nil)
	if tick.Alert || !tick.Missed.IsZero() || strings.Join(events, ",") != "expired,recovered" {
		t.Fatal(tick, events)
	}
}

func TestLegacyJournalOnlyReconcilesLatestMiss(t *testing.T) {
	for _, elapsed := range []time.Duration{time.Hour, 2 * time.Hour} {
		t.Run(elapsed.String(), func(t *testing.T) {
			c := senderSchedule(t, "1h")
			synctest.Test(t, func(t *testing.T) {
				rule := c.Sources["system"].Schedule
				start := time.Now().Add(-elapsed + 10*time.Second)
				tick, err := schedule.Load(c, "run-system", rule, start)
				must(t, err)
				tick.Due = start
				id := tick.ID()
				tick.Next, tick.Due, tick.Missed = start.Add(elapsed), time.Time{}, start
				must(t, tick.Save(c))
				a, err := Open(t.Context(), c, Options{Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
					if !q.Probe || q.Run != id || elapsed != time.Hour {
						t.Error("checked stale Run", q)
					}
					return repo.Snapshot{Root: repo.Root{Run: id}, Completed: start.Add(5 * time.Second)}, nil
				}})
				must(t, err)
				defer a.Close()
				serveFor(t, a, 2*time.Second)
				saved, err := schedule.Load(c, "run-system", rule, time.Now())
				must(t, err)
				if saved.Alert != (elapsed > time.Hour) || saved.Missed.IsZero() != (elapsed == time.Hour) {
					t.Fatal(saved)
				}
			})
		})
	}
}
