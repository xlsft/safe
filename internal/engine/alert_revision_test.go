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

func TestSourceAlertSurvivesScheduleChange(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		offline := true
		a, err := Open(t.Context(), c, Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				if offline {
					return repo.Snapshot{}, ErrParentOffline
				}
				return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
			},
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 65*time.Second)
		if strings.Join(events, ",") != "expired" {
			t.Fatal(events)
		}

		src := c.Sources["system"]
		src.Schedule.Every = "2h"
		c.Sources["system"] = src
		must(t, a.Reload(t.Context(), c))
		offline = false
		serveFor(t, a, 3*time.Second)
		tick, err := schedule.Load(c, "run-system", src.Schedule, time.Now())
		must(t, err)
		if tick.Alert || strings.Join(events, ",") != "expired,completed,recovered" {
			t.Fatal(tick, events)
		}
	})
}
