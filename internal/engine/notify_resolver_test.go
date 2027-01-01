package engine

import (
	"errors"
	"net/http"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/config"
)

func TestStartupDeadlineIncludesResolver(t *testing.T) {
	c := notificationPlan(t)
	v := c.Integrations["alerts"]
	v.Events = []string{"recovery_failed"}
	c.Integrations = map[string]config.Integration{"alerts": v}
	c.Recovery.Recipient = c.Runtime.State + "/absent.pub"
	synctest.Test(t, func(t *testing.T) {
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			t.Error("dispatched after cancellation")
			return nil, r.Context().Err()
		})
		done := make(chan struct{})
		a, e := Open(t.Context(), c, Options{AllowHooks: true, Resolve: func(config.Secret) ([]byte, error) {
			defer close(done)
			time.Sleep(time.Minute)
			return nil, errors.New("resolver timeout")
		}})
		must(t, e)
		defer a.Close()
		start := time.Now()
		e = a.Serve(t.Context())
		if !os.IsNotExist(e) {
			t.Fatal(e)
		}
		if time.Since(start) != 5*time.Second {
			t.Errorf("startup duration %s", time.Since(start))
		}
		// Options.Resolve has no cancellation argument. Let the late callback
		// return and verify that the worker left the alert for the next start.
		<-done
		synctest.Wait()
		file, err := nextQueued(c.Runtime.State + "/outbox/alerts")
		if err != nil || file == "" {
			t.Fatalf("queued startup alert: %q, %v", file, err)
		}
	})
}
