package network

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/schedule"
)

func serveApprovalTest(t *testing.T, a *engine.App, d time.Duration) {
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	must(t, a.Serve(ctx))
}

func TestMixedDelayedApprovalSkipsCapture(t *testing.T) {
	vault, client, c, log := commandPair(t)
	s := c.Sources["system"]
	s.Guard.MinSize = "100B"
	s.Schedule.Every = "1m"
	c.Sources["system"] = s
	old := client.http.Transport
	client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		if q.Action == "probe" {
			return nil, context.DeadlineExceeded
		}
		res, e := old.RoundTrip(r)
		if e == nil && q.Action == "upload" {
			if res.ProtoMajor != 2 {
				t.Errorf("expected HTTP/2, got %s", res.Proto)
			}
			res.Body = &droppedReply{ReadCloser: res.Body}
		}
		return res, e
	})
	opts := engine.Options{AllowHooks: true, Forward: client.Forward}
	a, e := engine.Open(t.Context(), c, opts)
	must(t, e)
	first := time.Now().Add(-55 * time.Second)
	_, e = schedule.Load(c, "run-system", s.Schedule, first)
	must(t, e)
	serveApprovalTest(t, a, 4*time.Second)
	must(t, a.Close())
	before, e := schedule.Load(c, "run-system", s.Schedule, time.Now())
	must(t, e)
	holds, e := vault.app.Snapshots(t.Context(), "archive", true)
	must(t, e)
	next := first.Add(time.Minute)
	if !before.Unconfirmed || len(holds) != 1 || !holds[0].Completed.Before(next) {
		t.Fatal(before, holds)
	}
	must(t, os.WriteFile(s.Server.Root+"/file", []byte(strings.Repeat("x", 200)), 0600))
	time.Sleep(time.Until(next))
	must(t, vault.app.Review(t.Context(), "web.system", holds[0].ID, true))
	client.http.Transport = old
	a, e = engine.Open(t.Context(), c, opts)
	must(t, e)
	defer a.Close()
	serveApprovalTest(t, a, 4*time.Second)
	after, e := schedule.Load(c, "run-system", s.Schedule, time.Now())
	must(t, e)
	rows, e := vault.app.Snapshots(t.Context(), "archive", false)
	must(t, e)
	hooks, e := os.ReadFile(log)
	must(t, e)
	if len(rows) != 2 || rows[0].Bytes != 200 || string(hooks) != "before\nafter\nbefore\nafter\n" || !after.Next.Equal(next.Add(time.Minute)) {
		t.Fatalf("receipts=%v next=%v hooks=%q", rows, after.Next, hooks)
	}
}
