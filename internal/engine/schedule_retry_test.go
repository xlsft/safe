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

func TestScheduleRetryAfterRestart(t *testing.T) {
	c := senderSchedule(t, "1m")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rule := c.Sources["system"].Schedule
		j, e := schedule.Load(c, "run-system", rule, start)
		must(t, e)
		j.Due = j.Next
		must(t, j.Save(c))
		first := j.ID()
		j.Due = start.Add(time.Minute)
		second := j.ID()
		time.Sleep(65 * time.Second)
		var requests, events []string
		a, e := Open(t.Context(), c, Options{Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
			requests = append(requests, q.Run)
			if len(requests) == 1 {
				return repo.Snapshot{}, ErrParentOffline
			}
			if q.Run == first {
				return repo.Snapshot{ID: "old", Root: repo.Root{Run: q.Run}, Completed: start}, nil
			}
			return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
		}, OnEvent: func(ev event.Event) { events = append(events, ev.Kind) }})
		must(t, e)
		defer a.Close()
		serveFor(t, a, 35*time.Second)
		j, e = schedule.Load(c, "run-system", rule, time.Now())
		must(t, e)
		if strings.Join(requests, ",") != first+","+first+","+second || strings.Join(events, ",") != "completed" || !j.Next.Equal(start.Add(2*time.Minute)) {
			t.Errorf("requests=%v events=%v next=%v", requests, events, j.Next.Sub(start))
		}
	})
}

func TestScheduleReviewFairness(t *testing.T) {
	c := senderSchedule(t, "24h")
	c.Sources["another"] = c.Sources["system"]
	c.Sources["healthy"] = c.Sources["system"]
	synctest.Test(t, func(t *testing.T) {
		for _, key := range []string{"system", "another"} {
			rule := c.Sources[key].Schedule
			j, e := schedule.Load(c, "run-"+key, rule, time.Now().Add(-2*time.Minute))
			must(t, e)
			j.Due = j.Next
			j.Missed = j.Due
			j.LastAttempt = j.ID()
			j.ReviewRun = j.ID()
			must(t, j.Advance(rule, time.Now()))
			j.Due = time.Time{}
			must(t, j.Save(c))
		}
		var probes, healthy int
		var events []string
		a, e := Open(t.Context(), c, Options{Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
			if q.Probe {
				probes++
				time.Sleep(6 * time.Second)
				return repo.Snapshot{}, ErrParentOffline
			}
			healthy++
			return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
		}, OnEvent: func(ev event.Event) { events = append(events, ev.Kind+" "+ev.Source) }})
		must(t, e)
		defer a.Close()
		serveFor(t, a, 125*time.Second)
		if healthy != 1 || probes < 2 || strings.Join(events, ",") != "completed healthy" {
			t.Errorf("probes=%d healthy=%d events=%v", probes, healthy, events)
		}
	})
}

func TestScheduleLaterExpiryDuringReconciliation(t *testing.T) {
	c := senderSchedule(t, "1m")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var events []string
		var captures, probes int
		var first string
		var online bool
		a, err := Open(t.Context(), c, Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				if q.Probe {
					probes++
					if q.Run != first {
						t.Errorf("probed another occurrence: %v", q)
					}
					if !online {
						return repo.Snapshot{}, ErrParentOffline
					}
					return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: start}, nil
				}
				captures++
				if captures == 1 {
					first = q.Run
					return repo.Snapshot{}, ErrUnconfirmed
				}
				if q.Run == first {
					t.Error("repeated the original capture")
				}
				return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
			},
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 119*time.Second)
		if len(events) > 0 {
			t.Fatal("expired before the second deadline", events)
		}
		serveFor(t, a, 150*time.Second)
		saved, err := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
		must(t, err)
		if !saved.Alert || !saved.Unconfirmed || !saved.Missed.Equal(start.Add(time.Minute)) ||
			captures != 1 || probes < 2 || strings.Join(events, ",") != "expired" {
			t.Fatal(saved, captures, probes, events)
		}
		online = true
		serveFor(t, a, 3*time.Second)
		if captures != 2 || strings.Join(events, ",") != "expired,completed,completed,recovered" {
			t.Fatal(captures, events)
		}
	})
}
