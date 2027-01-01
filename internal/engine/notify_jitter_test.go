package engine

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
)

func TestDeliveryBackoffJitter(t *testing.T) {
	c := notificationPlan(t)
	a := &App{cfg: c}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		a.emit(event.Event{Kind: "failed", Source: "web"})
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		last := time.Now()
		bound := time.Second
		calls := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if calls > 0 {
				if d := time.Since(last); d < bound*3/4 || d >= bound {
					t.Errorf("retry %d took %v, want jitter within [%v,%v)", calls, d, bound*3/4, bound)
				}
				bound = min(5*time.Minute, bound*2)
			}
			last = time.Now()
			calls++
			if calls == 13 {
				cancel()
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		})
		a.deliver(ctx, "audit")
		if calls != 13 {
			t.Fatalf("got %d attempts", calls)
		}
	})
}
