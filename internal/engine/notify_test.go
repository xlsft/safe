package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/integration/webhook"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func reject(t *testing.T, e error) {
	t.Helper()
	if e == nil {
		t.Fatal("unexpected success")
	}
}
func metricsText(a *App) string {
	w := httptest.NewRecorder()
	a.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeliveryOutbox(t *testing.T) {
	c, e := config.Load("../../examples/fleet/safe.yaml")
	must(t, e)
	c.Runtime.State = t.TempDir()
	c.Runtime.Cache = t.TempDir()
	missing := errors.New("secret unavailable")
	var enabled bool
	var seen event.Event
	a, e := Open(t.Context(), c, Options{AllowHooks: true, OnEvent: func(v event.Event) { seen = v }, Resolve: func(k config.Secret) ([]byte, error) {
		if !enabled {
			return nil, missing
		}
		if k.Key == "heartbeat_url" {
			return []byte("https://monitor.example.org/ping"), nil
		}
		return []byte("key"), nil
	}})
	must(t, e)
	defer a.Close()
	for _, v := range c.Integrations {
		if !errors.Is(a.send(t.Context(), c, v, event.Event{}), missing) {
			t.Fatal("ignored missing secret")
		}
	}
	enabled = true
	a.emit(event.Event{Kind: "failed", Source: "web"})
	if seen.ID == "" || seen.At.IsZero() || seen.Version != 1 {
		t.Fatal(seen)
	}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	deliver := func(name, host, contains, auth string, status int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		calls := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			body, e := io.ReadAll(r.Body)
			must(t, e)
			if r.Method != "POST" || r.URL.Host != host || !strings.Contains(string(body), contains) || r.Header.Get("Authorization") != auth {
				t.Fatalf("%s: %s %s", name, r.URL, body)
			}
			cancel()
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody}, nil
		})
		a.deliver(ctx, name)
		if calls != 1 {
			t.Fatalf("%s: %d calls", name, calls)
		}
	}
	deliver("uptime", "monitor.example.org", "", "", 204)
	deliver("alerts", "api.telegram.org", "failed", "", 200)
	deliver("audit", "hooks.example.org", seen.ID, "Bearer key", 429)
	files := func(name string) int {
		p, e := filepath.Glob(filepath.Join(c.Runtime.State, "outbox", name, "*.json"))
		must(t, e)
		return len(p)
	}
	if files("alerts") != 0 || files("audit") != 1 || !strings.Contains(metricsText(a), `safe_integration_errors_total{integration="audit"} 1`) {
		t.Fatal("failed delivery lost or successful delivery retained")
	}
	deliver("audit", "hooks.example.org", seen.ID, "Bearer key", 200)
	if files("audit") != 0 {
		t.Fatal("retry not acknowledged")
	}
	a.deliver(t.Context(), "removed")
	c = a.activeConfig()
	c.Runtime.Cache = filepath.Join(c.Runtime.State, "occupied")
	must(t, os.WriteFile(c.Runtime.Cache, nil, 0600))
	a.emit(event.Event{Kind: "completed"})
	if !strings.Contains(metricsText(a), `safe_integration_dropped_total{integration="audit"} 1`) {
		t.Fatal("missing disk failure metric")
	}
	w := httptest.NewRecorder()
	a.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/debug", nil))
	if w.Code != 404 {
		t.Fatal("unexpected diagnostics endpoint")
	}
}

func TestWebhookBoundaries(t *testing.T) {
	ctx := t.Context()
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	calls := 0
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("private transport details")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://other.example.org"}}, Body: http.NoBody}, nil
	})
	const url = "https://example.org"
	reject(t, webhook.Post(ctx, "http://example.org", "", nil))
	reject(t, webhook.Post(ctx, url, "", make(chan bool)))
	if e := webhook.Post(ctx, url, "", nil); e == nil || strings.Contains(e.Error(), "private") {
		t.Fatal(e)
	}
	if e := webhook.Post(ctx, url, "secret", nil); e == nil || e.Error() != "integration rejected event" {
		t.Fatalf("expected a redacted rejection, got %v", e)
	}
	if calls != 2 {
		t.Fatal("unexpected outbound request")
	}
}

func TestWebhookRetryAfter(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Integrations["audit"].Webhook.Token = config.Secret{}
	a := &App{cfg: c}
	a.emit(event.Event{Kind: "completed"})

	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		start := time.Now().UTC()
		steps := []struct {
			status int
			header string
			wait   time.Duration
			jitter bool
		}{
			{429, "30", 30 * time.Second, false},
			{503, start.Add(7 * time.Minute).Format(http.TimeFormat), 6*time.Minute + 30*time.Second, false},
			{429, "1", 4 * time.Second, true},
			{429, "0", 8 * time.Second, true},
			{429, start.Format(http.TimeFormat), 16 * time.Second, true},
			{429, "invalid", 32 * time.Second, true},
			{429, "10000000000", 64 * time.Second, true},
		}
		earliest, latest := start, start
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if now := time.Now(); now.Before(earliest) || now.After(latest) {
				t.Errorf("retried after %v, want [%v,%v]", now.Sub(start), earliest.Sub(start), latest.Sub(start))
			}
			if len(steps) == 0 {
				cancel()
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			}
			step := steps[0]
			steps = steps[1:]
			latest = time.Now().Add(step.wait)
			earliest = latest
			if step.jitter {
				earliest = latest.Add(-step.wait / 4)
				latest = latest.Add(-time.Nanosecond)
			}
			return &http.Response{StatusCode: step.status, Header: http.Header{"Retry-After": {step.header}}, Body: http.NoBody}, nil
		})
		a.deliver(ctx, "audit")
		if ctx.Err() != context.Canceled {
			t.Fatal("retry timed out")
		}
	})
}

func TestWebhookRetryAfterSurvivesRestart(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Integrations["audit"].Webhook.Token = config.Secret{}
	a := &App{cfg: c}
	a.emit(event.Event{Kind: "completed"})

	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		var payload string
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			b, err := io.ReadAll(r.Body)
			must(t, err)
			if payload == "" {
				payload = string(b)
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: http.NoBody}, nil
			}
			if elapsed := time.Since(start); elapsed != 30*time.Second {
				t.Errorf("retry after %v, want 30s", elapsed)
			}
			if string(b) != payload {
				t.Error("retry metadata leaked into the event")
			}
			cancel()
			return &http.Response{StatusCode: 204, Header: http.Header{}, Body: http.NoBody}, nil
		})
		first, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		a.deliver(first, "audit")
		// A second restart during the cooldown must not reset it either.
		restarted := &App{cfg: c}
		interrupted, stopAgain := context.WithTimeout(ctx, 10*time.Second)
		defer stopAgain()
		restarted.deliver(interrupted, "audit")
		restarted.deliver(ctx, "audit")
		if ctx.Err() != context.Canceled {
			t.Fatal("retry never arrived")
		}
	})
}

func TestRetryAfterWithoutScratch(t *testing.T) {
	for _, adapter := range []string{"audit", "alerts"} {
		t.Run(adapter, func(t *testing.T) {
			c, err := config.Load("../../examples/fleet/safe.yaml")
			must(t, err)
			c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
			v := c.Integrations[adapter]
			v.Events = []string{"completed", "failed"}
			c.Integrations = map[string]config.Integration{"audit": v}
			opts := Options{Resolve: func(config.Secret) ([]byte, error) { return []byte("temporary"), nil }}
			a := &App{cfg: c, opts: opts}
			a.emit(event.Event{Kind: "completed"})
			a.emit(event.Event{Kind: "failed"})
			dir := filepath.Join(c.Runtime.State, "outbox", "audit")
			files, err := os.ReadDir(dir)
			must(t, err)
			if len(files) != 2 {
				t.Fatal("expected two events")
			}
			original := http.DefaultTransport
			defer func() { http.DefaultTransport = original }()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				var calls []string
				http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
					b, err := io.ReadAll(r.Body)
					must(t, err)
					calls = append(calls, string(b))
					switch len(calls) {
					case 1:
						// The provider responds after the scratch budget is exhausted.
						c.Limits.Disk.Max = "1B"
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody}, nil
					case 2:
						if wait := time.Since(start); wait != 10*time.Minute {
							t.Errorf("retried after %v instead of 10m", wait)
						}
					case 3:
						cancel()
					}
					return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
				})
				first, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				a.deliver(first, "audit")
				(&App{cfg: c, opts: opts}).deliver(ctx, "audit")
				if len(calls) != 3 || calls[0] != calls[1] || !strings.Contains(calls[0], "completed") || !strings.Contains(calls[2], "failed") {
					t.Fatalf("unexpected payloads or delivery order: %q", calls)
				}
			})
			files, err = os.ReadDir(dir)
			must(t, err)
			if len(files) != 0 {
				t.Fatal("queue did not drain")
			}
		})
	}
}

func TestInterruptedWebhookKeepsBoundedCooldown(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Integrations["audit"].Webhook.Token = config.Secret{}
	a := &App{cfg: c}
	a.emit(event.Event{Kind: "completed"})
	dir := filepath.Join(c.Runtime.State, "outbox", "audit")
	c.Limits.Disk.Max = "1B"
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		start := time.Now()
		calls := 0
		http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				// Simulate a disappearing mount after dispatch. Neither a
				// journal rewrite nor a rename can record the response.
				must(t, os.Rename(dir, dir+".offline"))
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: http.NoBody}, nil
			}
			if wait := time.Since(start); wait != 5*time.Minute+10*time.Second {
				t.Errorf("interrupted delivery retried after %v", wait)
			}
			cancel()
			return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
		})
		first, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		a.deliver(first, "audit")
		must(t, os.Rename(dir+".offline", dir))
		(&App{cfg: c}).deliver(ctx, "audit")
		if calls != 2 {
			t.Fatalf("got %d attempts", calls)
		}
	})
}

func TestWebhookRequiresDurableReservation(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	v := c.Integrations["audit"]
	v.Webhook.Token = config.Secret{}
	a := &App{cfg: c}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("sent webhook without a durable reservation")
		return nil, nil
	})
	dir := t.TempDir()
	for _, file := range []string{"gone.json", "bad.retry-invalid.json"} {
		_, err = a.sendQueued(t.Context(), c, v, "audit", filepath.Join(dir, file), queuedEvent{Event: event.Event{Kind: "completed"}})
		reject(t, err)
	}
	src, dst := dir+"/source", dir+"/occupied"
	must(t, os.WriteFile(src, []byte("source"), 0600))
	must(t, os.WriteFile(dst, []byte("original"), 0600))
	must(t, moveQueued(src, src))
	reject(t, moveQueued(src, dst))
	body, err := os.ReadFile(dst)
	must(t, err)
	if string(body) != "original" {
		t.Error("overwrote another entry")
	}
}

func TestReloadDuringWebhookDispatch(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	v := c.Integrations["audit"]
	v.Webhook.Token = config.Secret{}
	c.Integrations = map[string]config.Integration{"audit": v}
	a := &App{cfg: c}
	a.emit(event.Event{Kind: "completed"})
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		entered, release := make(chan struct{}), make(chan struct{})
		start := time.Now()
		calls := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				close(entered)
				<-r.Context().Done()
				<-release
				return nil, context.Canceled
			}
			cancel()
			return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
		})
		done := make(chan struct{})
		stop := a.startAdapters(ctx, c)
		<-entered
		go func() {
			stop()
			stopNext := a.startAdapters(ctx, c)
			<-ctx.Done()
			stopNext()
			close(done)
		}()
		// The old worker still owns a provisional deadline. It will
		// release the reservation when the cancelled request returns.
		synctest.Wait()
		close(release)
		<-done
		if elapsed := time.Since(start); calls != 2 || elapsed > time.Second {
			t.Errorf("got %d requests in %v, expected prompt redelivery", calls, elapsed)
		}
	})
}

func TestLiteralStateDirectory(t *testing.T) {
	for _, dir := range []string{"state", "state[lab]", "state[", "state*", "state?"} {
		t.Run(dir, func(t *testing.T) {
			c, e := config.Load("../../examples/fleet/safe.yaml")
			must(t, e)
			base := t.TempDir()
			c.Runtime.State = filepath.Join(base, dir)
			c.Runtime.Cache = t.TempDir()
			c.Integrations["audit"].Webhook.Token = config.Secret{}
			a, e := Open(t.Context(), c, Options{AllowHooks: true})
			must(t, e)
			defer a.Close()
			a.emit(event.Event{Kind: "completed"})
			box := c.Runtime.State + "/outbox/audit"
			rows, e := os.ReadDir(box)
			must(t, e)
			if len(rows) != 1 {
				t.Fatal("missing event")
			}
			// A glob for state[lab], state* or state? would also match statea.
			other := filepath.Join(base, "statea", "outbox", "audit")
			must(t, os.MkdirAll(other, 0700))
			unrelated := filepath.Join(other, "000.json")
			must(t, os.WriteFile(unrelated, []byte(`{"kind":"completed","id":"other"}`), 0600))
			orig := http.DefaultTransport
			defer func() { http.DefaultTransport = orig }()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				var calls int
				http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
				})
				a.deliver(ctx, "audit")
				rows, e := os.ReadDir(box)
				must(t, e)
				_, e = os.Stat(unrelated)
				must(t, e)
				t.Logf("queued=1, sent=%d, remaining=%d", calls, len(rows))
				if calls != 1 || len(rows) > 0 {
					t.Fatal("queued event skipped")
				}
			})
		})
	}
}

func TestNextQueued(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "001.retry-2026-12-31T00:00:00Z.json")
	second := filepath.Join(dir, "002.json")
	check := func(want string) {
		t.Helper()
		got, err := nextQueued(dir)
		must(t, err)
		if got != want {
			t.Fatalf("next queued file = %q, want %q", got, want)
		}
	}

	_, err := nextQueued(filepath.Join(dir, "missing"))
	must(t, err)
	must(t, os.Mkdir(filepath.Join(dir, "000.json"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "000.tmp"), nil, 0600))
	must(t, os.Symlink(second, filepath.Join(dir, "000-link.json")))
	check("")
	must(t, os.WriteFile(second, nil, 0600))
	must(t, os.WriteFile(first, nil, 0600))
	check(first)
	must(t, os.Remove(first))
	check(second)
	_, err = nextQueued(second)
	reject(t, err)
}
