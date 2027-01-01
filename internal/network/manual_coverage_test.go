package network

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/schedule"
)

func manualCoverageServe(t *testing.T, a *engine.App, d time.Duration) {
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	must(t, a.Serve(ctx))
}

func TestMixedApprovalPreservesLaterMiss(t *testing.T) {
	vault, client, c, _ := commandPair(t)
	s := c.Sources["system"]
	s.Guard.MinSize = "100B"
	s.Limits.Timeout = "1m"
	c.Sources["system"] = s
	old := client.http.Transport
	client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		res, e := old.RoundTrip(r)
		if e == nil && q.Action == "command" {
			res.Body = &droppedReply{ReadCloser: res.Body}
		}
		return res, e
	})
	opts := engine.Options{AllowHooks: true, Forward: client.Forward}
	a, e := engine.Open(t.Context(), c, opts)
	must(t, e)
	_, e = vault.queue("", Request{Source: "web/system"})
	must(t, e)
	sender := hub{app: a}
	must(t, sender.step(t.Context(), client))
	holds, e := vault.app.Snapshots(t.Context(), "archive", true)
	must(t, e)
	if len(holds) != 1 {
		t.Fatal(holds)
	}
	// First scheduled capture arrives after this manual hold and cannot run.
	manualCoverageServe(t, a, time.Second)
	blocked, e := schedule.Load(c, "run-system", s.Schedule, time.Now())
	must(t, e)
	if !blocked.Missed.After(holds[0].Completed) || blocked.ReviewRun != holds[0].Run || blocked.LastAttempt == holds[0].Run {
		t.Fatal(blocked, holds)
	}
	must(t, a.Close())
	must(t, vault.app.Review(t.Context(), "web.system", holds[0].ID, true))
	client.http.Transport = old
	a, e = engine.Open(t.Context(), c, opts)
	must(t, e)
	defer a.Close()
	sender.app = a
	must(t, sender.step(t.Context(), client))
	manualCoverageServe(t, a, time.Second)
	after, e := schedule.Load(c, "run-system", s.Schedule, time.Now())
	must(t, e)
	if !after.Missed.Equal(blocked.Missed) || !after.AlertDue().Equal(blocked.Missed) {
		t.Fatalf("old hold %s, blocked due %s, new alert due %s, missed %s", holds[0].Completed, blocked.Missed, after.AlertDue(), after.Missed)
	}
}
