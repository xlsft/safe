package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

func TestFullOutboxRetainsIncidentAcrossRestart(t *testing.T) {
	c := notificationPlan(t)
	v := c.Integrations["audit"]
	v.Events = []string{"failed", "expired", "recovered"}
	c.Integrations = map[string]config.Integration{"audit": v, "second": v}
	dir := filepath.Join(c.Runtime.State, "outbox", "audit")
	must(t, os.MkdirAll(dir, 0700))
	for i := range 256 {
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-event.json", i)), []byte(`{"kind":"failed"}`), 0600))
	}
	synctest.Test(t, func(t *testing.T) {
		var emitted []string
		a := &App{cfg: c, opts: Options{OnEvent: func(v event.Event) { emitted = append(emitted, v.ID) }}}
		for _, kind := range []string{"expired", "recovered", "expired", "recovered"} {
			a.emit(event.Event{Kind: kind, Source: "web"})
			time.Sleep(time.Millisecond)
		}
		files, err := os.ReadDir(dir)
		must(t, err)
		if len(files) != 256 || strings.Contains(metricsText(a), "safe_integration_dropped_total") {
			t.Errorf("ordinary outbox size %d, metrics %s", len(files), metricsText(a))
		}
		for _, name := range []string{"audit", "second"} {
			var ids []string
			var failures int
			http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
				var ev event.Event
				must(t, json.NewDecoder(r.Body).Decode(&ev))
				if ev.Kind == "failed" {
					failures++
				} else {
					ids = append(ids, ev.ID)
				}
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			(&App{cfg: c}).deliver(ctx, name)
			cancel()
			want := emitted
			if name == "audit" {
				want = []string{emitted[0], emitted[3]}
				if failures != 256 {
					t.Errorf("got %d previous events", failures)
				}
			}
			if !slices.Equal(ids, want) {
				t.Errorf("%s delivered %v, want %v", name, ids, want)
			}
		}
	})
}

func TestIncidentJournalInterruptedPromotion(t *testing.T) {
	c := notificationPlan(t)
	a := &App{cfg: c}
	v := event.Event{ID: "same", Source: "web", Kind: "recovered", At: time.Now().UTC()}
	must(t, queueEvent(c, "audit", v))
	path := filepath.Join(c.Runtime.State, "incidents", "audit.json")
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	data, e := json.Marshal([]event.Event{v})
	must(t, e)
	must(t, os.WriteFile(path, data, 0600))
	must(t, a.enqueueIncident(c, "audit", v))
	must(t, a.enqueueIncident(c, "audit", event.Event{ID: "other", Source: "db", Kind: "expired", At: v.At}))
	must(t, a.enqueueIncident(c, "audit", v))
	pending, e := pendingIncidents(path)
	must(t, e)
	if len(pending) != 2 {
		t.Fatal(pending)
	}
	must(t, a.promoteIncident(c, "audit"))
	pending, e = pendingIncidents(path)
	must(t, e)
	if len(pending) != 1 || pending[0].ID != "other" {
		t.Fatal(pending)
	}
	c.Limits.Disk.Max = "1B"
	reject(t, a.promoteIncident(c, "audit"))
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0700))
	reject(t, a.enqueueIncident(c, "audit", v))
	reject(t, a.promoteIncident(c, "audit"))
}

func TestRecoveryFailureDrainsStartupAlertsWithoutHeartbeat(t *testing.T) {
	c := notificationPlan(t)
	c.Recovery.Recipient = filepath.Join(c.Runtime.State, "absent.pub")
	var calls int
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.telegram.org" {
			t.Errorf("unexpected startup delivery to %s", r.URL.Host)
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !strings.Contains(payload["text"], "recovery_failed") {
			t.Errorf("unexpected startup alert %v, %v", payload, err)
		}
		calls++
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	for range 2 {
		a, err := Open(t.Context(), c, Options{AllowHooks: true, Resolve: func(config.Secret) ([]byte, error) { return []byte("https://monitor.example.org"), nil }})
		must(t, err)
		err = a.Serve(t.Context())
		if !os.IsNotExist(err) {
			t.Fatalf("startup error %v", err)
		}
		a.Close()
	}
	if calls != 2 {
		t.Errorf("received %d alerts after two failed starts", calls)
	}
}

func TestStartupDeliveryBoundAndCooldown(t *testing.T) {
	c := notificationPlan(t)
	v := c.Integrations["audit"]
	v.Events = []string{"recovery_failed"}
	c.Integrations = map[string]config.Integration{"audit": v}
	a := &App{cfg: c}
	synctest.Test(t, func(t *testing.T) {
		a.emit(event.Event{Kind: "recovery_failed"})
		calls := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody}, nil
		})
		start := time.Now()
		a.flushStartup(t.Context(), c)
		if time.Since(start) != 5*time.Second || calls != 1 {
			t.Fatalf("slow provider: %v, %d attempts", time.Since(start), calls)
		}
		a.flushStartup(t.Context(), c)
		a.flushStartup(t.Context(), c)
		file, err := nextQueued(filepath.Join(c.Runtime.State, "outbox", "audit"))
		must(t, err)
		if calls != 2 || file == "" || !strings.Contains(metricsText(a), `safe_integration_errors_total{integration="audit"} 1`) {
			t.Fatalf("startup calls %d, pending %q, metrics %s", calls, file, metricsText(a))
		}
	})
}
