package network

import (
	"os"
	"testing"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
)

func TestNetReviewCheckpoint(t *testing.T) {
	for _, want := range []string{"completed", "held"} {
		t.Run(want, func(t *testing.T) {
			vault, client, cfg, _ := commandPair(t)
			q := Request{Source: "web/system"}
			job, e := vault.queue("", q)
			must(t, e)
			path := vault.app.Config().Runtime.State + "/.safe-verify"
			// Block the checkpoint after Ready, even if the tests run as root.
			s := cfg.Sources["system"]
			s.Server.Hooks.Before = []string{"/bin/sh", "-c", `mv "$1" "$1.saved" && : > "$1"`, "_", path}
			if want == "held" {
				s.Guard.MinSize = "100B"
			}
			cfg.Sources["system"] = s
			var events []event.Event
			a, e := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: client.Forward, OnEvent: func(ev event.Event) { events = append(events, ev) }})
			must(t, e)
			defer a.Close()
			h := hub{app: a}
			must(t, h.step(t.Context(), client))
			must(t, os.Remove(path))
			must(t, os.Rename(path+".saved", path))
			rows, e := vault.app.Snapshots(t.Context(), "archive", want == "held")
			must(t, e)
			if len(rows) != 1 || rows[0].Run != job.ID {
				t.Fatal(rows)
			}
			vault.Lock()
			j := vault.data.job(q.Source)
			vault.Unlock()
			if j.ID != job.ID || j.Result != want || len(events) != 1 || events[0].Kind != want || events[0].Run != job.ID {
				t.Fatalf("published %s, command %v, events %v", want, j, events)
			}
		})
	}
}
