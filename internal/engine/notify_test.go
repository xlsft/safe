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
		}{
			{429, "30", 30 * time.Second},
			{503, start.Add(7 * time.Minute).Format(http.TimeFormat), 6*time.Minute + 30*time.Second},
			{429, "1", 4 * time.Second},
			{429, "0", 8 * time.Second},
			{429, start.Format(http.TimeFormat), 16 * time.Second},
			{429, "invalid", 32 * time.Second},
			{429, "10000000000", 64 * time.Second},
		}
		next := start
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if now := time.Now(); !now.Equal(next) {
				t.Errorf("retried after %v, want %v", now.Sub(start), next.Sub(start))
			}
			if len(steps) == 0 {
				cancel()
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			}
			step := steps[0]
			steps = steps[1:]
			next = next.Add(step.wait)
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
