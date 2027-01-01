package network

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/schedule"
)

func manualApprovalServe(t *testing.T, a *engine.App, d time.Duration) {
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	must(t, a.Serve(ctx))
}

func TestMixedManualHoldRecoversAfterApproval(t *testing.T) {
	vault, client, c, log := commandPair(t)
	s := c.Sources["system"]
	s.Guard.MinSize = "100B"
	s.Limits.Timeout = "1m"
	c.Sources["system"] = s
	var events []string
	opts := engine.Options{AllowHooks: true, Forward: client.Forward, OnEvent: func(e event.Event) { events = append(events, e.Kind) }}
	a, e := engine.Open(t.Context(), c, opts)
	must(t, e)
	_, e = schedule.Load(c, "run-system", s.Schedule, time.Now().Add(-2*time.Minute))
	must(t, e)
	must(t, os.Rename(s.Server.Root+"/file", s.Server.Root+"/saved"))
	must(t, os.Rename(s.Server.Root, s.Server.Root+"-down"))
	manualApprovalServe(t, a, 2*time.Second)
	must(t, os.Rename(s.Server.Root+"-down", s.Server.Root))
	_, e = vault.queue("", Request{Source: "web/system"})
	must(t, e)
	sender := hub{app: a}
	must(t, sender.step(t.Context(), client))
	holds, e := vault.app.Snapshots(t.Context(), "archive", true)
	must(t, e)
	if len(holds) != 1 {
		t.Fatal(holds, events)
	}
	before, e := os.ReadFile(log)
	must(t, e)
	must(t, vault.app.Review(t.Context(), "web.system", holds[0].ID, true))
	must(t, a.Close())
	a, e = engine.Open(t.Context(), c, opts)
	must(t, e)
	defer a.Close()
	sender.app = a
	must(t, sender.step(t.Context(), client))
	manualApprovalServe(t, a, 2*time.Second)
	rows, e := vault.app.Snapshots(t.Context(), "archive", false)
	must(t, e)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	after, e := schedule.Load(c, "run-system", s.Schedule, time.Now())
	must(t, e)
	hooks, e := os.ReadFile(log)
	must(t, e)
	if string(hooks) != string(before) || after.Alert || !after.Missed.IsZero() ||
		strings.Join(events, ",") != "expired,failed,held,recovered" {
		t.Fatalf("approved %s, events %q, alert=%t, next=%s, hooks=%q",
			rows[0].Completed, events, after.Alert, after.Next, hooks)
	}
}
