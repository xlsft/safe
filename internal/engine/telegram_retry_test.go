package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/integration/telegram"
	"github.com/xlsft/safe/integration/webhook"
)

func TestTelegramRetryAfterRestart(t *testing.T) {
	c := notificationPlan(t)
	opts := Options{Resolve: func(config.Secret) ([]byte, error) { return []byte("token"), nil }}
	synctest.Test(t, func(t *testing.T) {
		a := &App{cfg: c, opts: opts}
		a.emit(event.Event{Kind: "failed", Source: "web"})
		start := time.Now()
		calls := 0
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		defer cancel()
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"error_code":429,"parameters":{"retry_after":60}}`))}, nil
			}
			if elapsed := time.Since(start); elapsed < time.Minute {
				t.Errorf("retry before Telegram deadline: %v", elapsed)
			}
			cancel()
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		once, stop := context.WithTimeout(ctx, 2*time.Second)
		a.deliver(once, "alerts")
		stop()
		if calls != 1 {
			t.Errorf("calls before restart: %d", calls)
		}
		(&App{cfg: c, opts: opts}).deliver(ctx, "alerts")
		if calls != 2 {
			t.Fatalf("calls after restart: %d", calls)
		}
	})
}

func TestTelegramRetryBounds(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	for _, tc := range []struct {
		body    string
		seconds time.Duration
	}{
		{`{"parameters":{"retry_after":60}}`, 60},
		{`{"parameters":{"retry_after":2}}`, 30},
		{`{"parameters":{"retry_after":-2}}`, 30},
		{`{"parameters":{"retry_after":18446744073709551615}}`, 30},
		{strings.Repeat(" ", 16<<10) + `{"parameters":{"retry_after":60}}`, 30},
	} {
		http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		err := telegram.Send(t.Context(), "test", "alerts", event.Event{})
		if e, ok := errors.AsType[*webhook.Rejection](err); !ok || e.RetryAfter != tc.seconds*time.Second {
			t.Errorf("got %#v for delay %v", err, tc.seconds)
		}
	}
}
