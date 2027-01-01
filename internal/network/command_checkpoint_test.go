package network

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
)

func TestNetReviewCheckpoint(t *testing.T) {
	for _, want := range []string{"completed", "held", "failed"} {
		t.Run(want, func(t *testing.T) {
			vault, client, cfg, _ := commandPair(t)
			q := Request{Source: "web/system"}
			job, e := vault.queue("", q)
			must(t, e)
			path := vault.app.Config().Runtime.State + "/.safe-verify"
			// Block the post-publication checkpoint independently of the
			// pre-publication journal. Blocking both must prevent publication.
			s := cfg.Sources["system"]
			s.Server.Hooks.Before = []string{"/bin/sh", "-c", `mv "$1" "$1.saved" && : > "$1"`, "_", path}
			if want != "failed" {
				r, _, err := vault.app.Lookup(t.Context(), "archive", strings.Repeat("0", 64))
				if r == nil || err == nil {
					t.Fatalf("expected an empty repository: %v", err)
				}
				path += fmt.Sprintf("/receipts-%x-%x", sha256.Sum256([]byte(r.ID)), sha256.Sum256([]byte("web.system")))
				s.Server.Hooks.Before = []string{"/bin/mkdir", path}
			}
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
			if want == "failed" {
				must(t, os.Rename(path+".saved", path))
			}
			rows, e := vault.app.Snapshots(t.Context(), "archive", want == "held")
			must(t, e)
			if want == "failed" {
				if len(rows) != 0 {
					t.Fatal("published without journal", rows)
				}
			} else if len(rows) != 1 || rows[0].Run != job.ID {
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
