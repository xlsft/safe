package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestQueuedBackupExpiresWhileWorkerBusy(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "continuous"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			c := senderSchedule(t, "1h")
			c.Limits.Concurrency = 1
			slow := c.Sources["system"]
			slow.Limits.Timeout = "1h"
			slow.Schedule = config.Schedule{Cron: "0 1 * * *"}
			c.Sources["slow"] = slow
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				const busy = 3*time.Minute + 500*time.Millisecond
				entered := make(chan struct{})
				var events []string
				a, err := Open(t.Context(), c, Options{
					Forward: func(ctx context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
						if q.Source == "slow" {
							close(entered)
							time.Sleep(busy)
						} else if got := time.Since(start); got != busy {
							t.Errorf("worker released at %v, backup started at %v", busy, got)
						} else if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != time.Minute {
							t.Errorf("backup did not receive its full timeout: %v", deadline)
						}
						return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
					},
					OnEvent: func(ev event.Event) {
						if ev.Source == "system" {
							if ev.Kind == "expired" && time.Since(start) != 61*time.Second {
								t.Errorf("expired at %v", time.Since(start))
							}
							events = append(events, ev.Kind)
						}
					},
				})
				must(t, err)
				defer a.Close()
				done := make(chan error, 1)
				go func() {
					_, err := a.Run(t.Context(), "slow")
					done <- err
				}()
				<-entered
				if restart {
					serveFor(t, a, 30*time.Second)
				}
				go func() {
					time.Sleep(time.Until(start.Add(90 * time.Second)))
					if text := metricsText(a); !strings.Contains(text, "safe_runs_active 1\n") ||
						!strings.Contains(text, "safe_runs_queued 1\n") {
						t.Error(text)
					}
				}()
				serveFor(t, a, time.Until(start.Add(260*time.Second)))
				must(t, <-done)
				if !slices.Equal(events, []string{"expired", "completed", "recovered"}) {
					t.Fatal(events)
				}
				if text := metricsText(a); !strings.Contains(text, "safe_runs_queued 0\n") ||
					!strings.Contains(text, "safe_runs_active 0\n") {
					t.Error(text)
				}
			})
		})
	}
}

func TestQueuedBackupReleasesWorkerOnJournalError(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		a, err := Open(t.Context(), c, Options{
			Forward: func(context.Context, Offer, Capture) (repo.Snapshot, error) {
				t.Error("capture started without an admission record")
				return repo.Snapshot{}, ErrParentOffline
			},
		})
		must(t, err)
		defer a.Close()
		must(t, a.acquireWorker(t.Context()))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- a.Serve(ctx) }()
		synctest.Wait()
		path := c.Runtime.State + "/ticks/run-system.json"
		must(t, os.Remove(path))
		must(t, os.Mkdir(path, 0700))
		<-a.available
		reject(t, <-done)
		if len(a.available) != 0 {
			t.Error("journal failure leaked the worker")
		}
	})
}
