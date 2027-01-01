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
