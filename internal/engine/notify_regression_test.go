package engine

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func notificationPlan(t *testing.T) *config.Config {
	c, e := config.Load("../../examples/fleet/safe.yaml")
	must(t, e)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Metrics = nil
	c.Integrations["audit"].Webhook.Token = config.Secret{}
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	return c
}

func TestConcurrentOutboxLimit(t *testing.T) {
	c := notificationPlan(t)
	c.Integrations = map[string]config.Integration{"audit": c.Integrations["audit"]}
	a := &App{cfg: c}
	dir := filepath.Join(c.Runtime.State, "outbox", "audit")
	must(t, os.MkdirAll(dir, 0700))
	for i := range 255 {
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-event.json", i)), []byte(`{"kind":"failed"}`), 0600))
	}
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for range 12 {
		wg.Go(func() { <-gate; a.emit(event.Event{Kind: "completed"}) })
	}
	close(gate)
	wg.Wait()
	entries, e := os.ReadDir(dir)
	must(t, e)
	if len(entries) != 256 || !strings.Contains(metricsText(a), `safe_integration_dropped_total{integration="audit"} 11`) {
		t.Errorf("bounded queue has %d entries", len(entries))
	}
}

func TestDeliveryStopDoesNotCountProviderErrors(t *testing.T) {
	c := notificationPlan(t)
	c.Integrations = map[string]config.Integration{"audit": c.Integrations["audit"]}
	a := &App{cfg: c}
	a.emit(event.Event{Kind: "completed"})
	started := make(chan struct{})
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	stop := a.startAdapters(t.Context(), c)
	<-started
	stop()
	if m := metricsText(a); strings.Contains(m, "safe_integration_errors_total") {
		t.Error(m)
	}
}

func TestHeartbeatCancellationAndTimeout(t *testing.T) {
	c := notificationPlan(t)
	a := &App{cfg: c, opts: Options{Resolve: func(config.Secret) ([]byte, error) { return []byte("https://monitor.example.org"), nil }}}
	synctest.Test(t, func(t *testing.T) {
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		a.deliver(ctx, "uptime")
		if !strings.Contains(metricsText(a), `safe_integration_errors_total{integration="uptime"} 1`) {
			t.Fatal(metricsText(a))
		}
	})
}

func TestRetryAfterSurvivesSubscriptionChangeAndHeartbeatRestart(t *testing.T) {
	for _, name := range []string{"audit", "uptime"} {
		t.Run(name, func(t *testing.T) {
			c := notificationPlan(t)
			c.Integrations = map[string]config.Integration{name: c.Integrations[name]}
			opts := Options{Resolve: func(config.Secret) ([]byte, error) { return []byte("https://monitor.example.org"), nil }}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				a := &App{cfg: c, opts: opts}
				a.emit(event.Event{Kind: "completed"})
				time.Sleep(time.Millisecond)
				a.emit(event.Event{Kind: "failed"})
				count := 0
				http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
					count++
					if count == 1 {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody}, nil
					}
					if d := time.Since(start); d < 600*time.Second {
						t.Errorf("request #%d after %v, wanted >=600s", count, d)
					}
					return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
				})
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				a.deliver(ctx, name)
				if name == "audit" {
					// Simulate the rejected entry being discarded independently
					// of the worker that will deliver the next event.
					file, err := nextQueued(filepath.Join(c.Runtime.State, "outbox", name))
					must(t, err)
					must(t, os.Remove(file))
					v := c.Integrations[name]
					v.Events = []string{"failed"}
					c.Integrations[name] = v
				}
				must(t, c.Validate())
				restarted := &App{cfg: c, opts: opts}
				ctx2, cancel2 := context.WithTimeout(t.Context(), 601*time.Second)
				defer cancel2()
				restarted.deliver(ctx2, name)
				if count != 2 {
					t.Errorf("%d delivery attempts, want first attempt plus one after cooldown", count)
				}
			})
		})
	}
}

func TestInvalidIntegrationDeadline(t *testing.T) {
	c := notificationPlan(t)
	file := retryPath(c, "audit")
	must(t, os.MkdirAll(filepath.Dir(file), 0700))
	must(t, os.WriteFile(file, []byte("invalid"), 0600))
	reject(t, waitRetry(t.Context(), c, "audit"))
	must(t, os.Remove(file))
	must(t, os.Mkdir(file, 0700))
	reject(t, waitRetry(t.Context(), c, "audit"))
}

func TestUnsubscribedEventWithLegacyDeadline(t *testing.T) {
	c := notificationPlan(t)
	v := c.Integrations["audit"]
	v.Events = []string{"failed"}
	a := &App{cfg: c}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		ev := queuedEvent{Event: event.Event{Kind: "completed"}, RetryAt: time.Now().Add(time.Minute)}
		_, err := a.sendQueued(ctx, c, v, "audit", "first.json", ev)
		if err != context.DeadlineExceeded {
			t.Fatal(err)
		}
		_, err = a.sendQueued(t.Context(), c, v, "audit", "first.json", ev)
		must(t, err)
		if time.Now().Before(ev.RetryAt) {
			t.Fatal("discarded event before its legacy deadline")
		}
	})
}

func TestParentAdmissionRetriesHaveOneTerminalEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, e := config.Load("../../examples/network/gitlab.yaml")
		must(t, e)
		c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
		s := c.Sources["system"]
		s.Schedule = config.Schedule{Every: "1h"}
		c.Sources["system"] = s
		var rows []event.Event
		calls := 0
		a, e := Open(t.Context(), c, Options{OnEvent: func(v event.Event) { rows = append(rows, v) }, Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
			calls++
			if calls < 3 {
				return repo.Snapshot{}, ErrParentOffline
			}
			return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, nil
		}})
		must(t, e)
		defer a.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		defer cancel()
		must(t, a.Serve(ctx))
		if calls != 3 || len(rows) != 1 || rows[0].Kind != "completed" || strings.Contains(metricsText(a), `result="failed"`) {
			t.Errorf("got %d terminal events for %d attempts of one occurrence", len(rows), calls)
		}
	})
}
