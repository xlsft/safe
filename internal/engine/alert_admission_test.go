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
	"github.com/xlsft/safe/internal/state"
)

func TestAdmissionDeadlineSurvivesRestart(t *testing.T) {
	for _, failure := range []error{ErrParentOffline, state.ErrBusy} {
		t.Run(failure.Error(), func(t *testing.T) {
			c := senderSchedule(t, "24h")
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var events []string
				var run string
				admissionErr := failure
				opts := Options{
					Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						if run == "" {
							run = q.Run
						}
						if q.Probe || q.Run != run {
							t.Errorf("unexpected retry: %+v", q)
						}
						if admissionErr != nil {
							return repo.Snapshot{}, admissionErr
						}
						return repo.Snapshot{Root: repo.Root{Run: run}, Completed: time.Now()}, nil
					},
					OnEvent: func(ev event.Event) {
						if ev.Kind == "expired" && time.Since(start) != 61*time.Second {
							t.Errorf("expired at %v", time.Since(start))
						}
						events = append(events, ev.Kind)
					},
				}
				serve := func(d time.Duration) {
					a, err := Open(t.Context(), c, opts)
					must(t, err)
					serveFor(t, a, d)
					must(t, a.Close())
				}
				// Stop between retries, including for the one-second lock backoff.
				serve(time.Second / 2)
				time.Sleep(time.Until(start.Add(15 * time.Second)))
				admissionErr = ErrParentOffline
				serve(125 * time.Second)
				if strings.Join(events, ",") != "expired" {
					t.Fatal(events)
				}
				admissionErr = nil
				serve(2 * time.Second)
				tick, err := schedule.Load(c, "run-system", c.Sources["system"].Schedule, time.Now())
				must(t, err)
				if tick.Alert || !tick.Due.IsZero() || !tick.Next.Equal(start.Add(24*time.Hour)) ||
					strings.Join(events, ",") != "expired,completed,recovered" {
					t.Fatal(tick, events)
				}
			})
		})
	}
}

func TestInterruptedAdmissionRetryChecksReceipt(t *testing.T) {
	c := senderSchedule(t, "24h")
	synctest.Test(t, func(t *testing.T) {
		var receipt repo.Snapshot
		var events []string
		attempts := 0
		a, err := Open(t.Context(), c, Options{
			Forward: func(ctx context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				attempts++
				switch attempts {
				case 1:
					return repo.Snapshot{}, ErrParentOffline
				case 2:
					receipt = repo.Snapshot{ID: "published", Root: repo.Root{Run: q.Run}, Completed: time.Now()}
					<-ctx.Done()
					return repo.Snapshot{}, ErrUnconfirmed
				default:
					return receipt, nil
				}
			},
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 35*time.Second)
		time.Sleep(time.Minute)
		serveFor(t, a, 2*time.Second)
		if attempts != 3 || len(events) != 0 {
			t.Fatal(attempts, events)
		}
	})
}
