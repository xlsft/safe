package engine

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestScheduleLateReplyKeepsNextInterval(t *testing.T) {
	for _, mode := range []string{"delayed", "lost", "late-publication"} {
		t.Run(mode, func(t *testing.T) {
			c := senderSchedule(t, "1m")
			synctest.Test(t, func(t *testing.T) {
				rule := c.Sources["system"].Schedule
				start := time.Now().Add(-59 * time.Second)
				tick, err := schedule.Load(c, "run-system", rule, start)
				must(t, err)
				tick.Due = start
				first := tick.ID()
				tick.Due = start.Add(time.Minute)
				second := tick.ID()
				receipt := repo.Snapshot{Root: repo.Root{Run: first}, Completed: time.Now()}
				var runs []string
				a, err := Open(t.Context(), c, Options{
					Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						if q.Probe {
							if mode != "lost" || q.Run != first {
								t.Error("unexpected probe", q)
							}
							return receipt, nil
						}
						runs = append(runs, q.Run)
						if len(runs) == 1 {
							time.Sleep(2 * time.Second)
							switch mode {
							case "lost":
								return repo.Snapshot{}, ErrUnconfirmed
							case "late-publication":
								receipt.Completed = time.Now()
							}
							return receipt, nil
						}
						return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
					},
				})
				must(t, err)
				defer a.Close()
				serveFor(t, a, 3*time.Second)
				want := []string{first, second}
				if mode == "late-publication" {
					want = want[:1]
				}
				saved, err := schedule.Load(c, "run-system", rule, time.Now())
				must(t, err)
				if !slices.Equal(runs, want) || !saved.Next.Equal(start.Add(2*time.Minute)) {
					t.Fatalf("runs %v, want %v, next %v", runs, want, saved.Next)
				}
			})
		})
	}
}
