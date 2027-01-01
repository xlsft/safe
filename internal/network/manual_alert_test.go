package network

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/schedule"
)

func TestRemoteManualRecoversAlert(t *testing.T) {
	for _, mode := range []string{"direct", "probe"} {
		t.Run(mode, func(t *testing.T) {
			vault, client, c, _ := commandPair(t)
			src := c.Sources["system"]
			rule := src.Schedule
			missed := time.Now().Add(-time.Hour)
			tick, err := schedule.Load(c, "run-system", rule, missed)
			must(t, err)
			tick.Due = missed
			tick.LastAttempt = tick.ID()
			tick.Alert, tick.Missed, tick.Due = true, missed, time.Time{}
			must(t, tick.Advance(rule, time.Now()))
			must(t, tick.Save(c))
			var events []string
			a, err := engine.Open(t.Context(), c, engine.Options{
				AllowHooks: true, Forward: client.Forward,
				OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			})
			must(t, err)
			defer a.Close()
			check := func(expectAlert bool) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				must(t, a.Serve(ctx))
				saved, err := schedule.Load(c, "run-system", rule, time.Now())
				must(t, err)
				if saved.Alert != expectAlert || saved.Missed.IsZero() == expectAlert || !saved.Next.Equal(tick.Next) {
					t.Fatal(saved, events)
				}
			}
			req := Request{Source: "web/system", Action: "run"}
			job, err := vault.queue("", req)
			must(t, err)
			sender := hub{app: a}
			if mode == "probe" {
				tr := client.http.Transport
				client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
					var q Request
					must(t, decode(r.Header.Get("X-Safe"), &q))
					res, err := tr.RoundTrip(r)
					if err == nil && q.Action == "command" {
						res.Body = &droppedReply{ReadCloser: res.Body}
					}
					return res, err
				})
				must(t, sender.step(t.Context(), client))
				check(true)
			}
			must(t, sender.step(t.Context(), client))
			req.Action = "status"
			out, err := vault.operate(t.Context(), "", Member{Role: "admin"}, req, nil)
			must(t, err)
			if len(out.Status) != 1 || out.Status[0].LastCommand != job.ID ||
				out.Status[0].Result != "completed" || out.Status[0].Latest == "" {
				t.Fatal(out.Status)
			}
			check(false)
			check(false)
			if strings.Join(events, ",") != "completed,recovered" {
				t.Fatal(events)
			}
		})
	}
}
