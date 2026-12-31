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
