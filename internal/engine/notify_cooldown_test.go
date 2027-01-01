package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
)

func TestPromotedIncidentRespectsAdapterCooldown(t *testing.T) {
	c := notificationPlan(t)
	v := c.Integrations["audit"]
	v.Events = []string{"expired", "completed", "failed"}
	c.Integrations = map[string]config.Integration{"audit": v}
	must(t, c.Validate())
	a := &App{cfg: c}
	synctest.Test(t, func(t *testing.T) {
		for range 256 {
			a.emit(event.Event{Kind: "failed", Source: "db"})
			time.Sleep(time.Millisecond)
		}
		a.emit(event.Event{Kind: "expired", Source: "web"})
		ctx1, stop1 := context.WithCancel(t.Context())
		ctx2, stop2 := context.WithCancel(t.Context())
		ctx3, stop3 := context.WithTimeout(t.Context(), 11*time.Minute)
		defer stop1()
		defer stop2()
		defer stop3()
		var rejected time.Time
		count := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			var ev event.Event
			must(t, json.NewDecoder(r.Body).Decode(&ev))
			count++
			switch count {
			case 1:
				stop1()
			case 257:
				if ev.Kind != "completed" {
					t.Fatal(ev)
				}
				rejected = time.Now()
				stop2()
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody}, nil
			case 258:
				if wait := time.Since(rejected); wait < 10*time.Minute || ev.Kind != "expired" {
					t.Errorf("first dispatch after restart %s after %v instead of >=10m", ev.Kind, wait)
				}
				stop3()
			}
			return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
		})
		a.deliver(ctx1, "audit")
		time.Sleep(time.Millisecond)
		a.emit(event.Event{Kind: "completed", Source: "db"})
		// Temporary failure of cache volume, while outbox on state volume still operates.
		must(t, os.Rename(c.Runtime.Cache, c.Runtime.Cache+".old"))
		must(t, os.WriteFile(c.Runtime.Cache, nil, 0600))
		a.deliver(ctx2, "audit")
		must(t, os.Remove(c.Runtime.Cache))
		must(t, os.Rename(c.Runtime.Cache+".old", c.Runtime.Cache))
		(&App{cfg: c}).deliver(ctx3, "audit")
		if count != 258 {
			t.Fatal(count)
		}
	})
}

func TestAdapterRejectsUnreadableReservations(t *testing.T) {
	c := notificationPlan(t)
	dir := c.Runtime.State + "/outbox/audit"
	must(t, os.MkdirAll(dir, 0700))
	must(t, os.WriteFile(dir+"/scratch", nil, 0600))
	must(t, waitRetry(t.Context(), c, "audit"))
	must(t, os.WriteFile(dir+"/late.retry-invalid.json", nil, 0600))
	reject(t, waitRetry(t.Context(), c, "audit"))
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.WriteFile(dir, nil, 0600))
	reject(t, waitRetry(t.Context(), c, "audit"))
}
