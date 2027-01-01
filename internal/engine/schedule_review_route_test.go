package engine

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestObserveReviewAcrossRoute(t *testing.T) {
	for _, decision := range []string{"approved", "offline"} {
		t.Run(decision, func(t *testing.T) {
			c := senderSchedule(t, "2m")
			synctest.Test(t, func(t *testing.T) {
				var events, captures []string
				var held string
				var checked bool
				start := time.Now()
				a, err := Open(t.Context(), c, Options{
					Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}
						if !q.Probe {
							captures = append(captures, q.Target)
							if held != "" {
								return snap, nil
							}
							held = q.Run
						} else if q.Target != "archive" || q.Run != held {
							t.Errorf("review went to %s for %s, want archive for %s", q.Target, q.Run, held)
							return repo.Snapshot{}, repo.ErrMissing
						} else if time.Since(start) >= 70*time.Second {
							checked = true
							if decision == "offline" {
								return repo.Snapshot{}, ErrParentOffline
							}
							snap.Completed = start.Add(70 * time.Second)
							return snap, nil
						}
						snap.Reason = "guard"
						return snap, ErrHeld
					},
					OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
				})
				must(t, err)
				defer a.Close()
				go func() {
					time.Sleep(65 * time.Second)
					next := c.Clone()
					src := next.Sources["system"]
					src.Parent = "other"
					next.Sources["system"] = src
					if err := a.Reload(t.Context(), next); err != nil {
						t.Error(err)
					}
				}()
				serveFor(t, a, 135*time.Second)
				want := "held,expired,recovered,completed"
				if decision == "offline" {
					want = "held,expired,completed,recovered"
				}
				if !checked || strings.Join(captures, ",") != "archive,other" ||
					strings.Join(events, ",") != want {
					t.Fatal(checked, captures, events)
				}
			})
		})
	}
}
