package network

import (
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
)

// A node can rejoin another registry under the same network and parent
// names. Neither a probe nor an acknowledgement belongs to that registry.
func TestCommandRegistryChange(t *testing.T) {
	for _, fault := range []string{"lost-ack", "lost-reply"} {
		t.Run(fault, func(t *testing.T) {
			first, c1, cfg, log := commandPair(t)
			second, c2, _, _ := commandPair(t)
			id := NewIdentity()
			for _, vault := range []*hub{first, second} {
				must(t, vault.update(func(d *registry) error {
					d.Members = map[string]Member{id.ID(): {Name: "web", Role: "node", Until: time.Now().Add(time.Hour)}}
					return nil
				}))
			}
			must(t, os.MkdirAll(dir(cfg), 0700))
			must(t, os.WriteFile(dir(cfg)+"/identity", []byte(encode(id)), 0600))
			if fault == "lost-ack" {
				cfg.Sources["system"].Server.Hooks.Before[2] += "; exit 1"
			}
			job, err := first.queue("", Request{Source: "web/system"})
			must(t, err)
			var events []event.Event
			for i, profile := range []Profile{c1.Profile, c2.Profile, c1.Profile} {
				must(t, os.WriteFile(dir(cfg)+"/parent", []byte(encode(profile)), 0600))
				client, err := parent(cfg)
				must(t, err)
				transport := client.http.Transport
				defer transport.(*http.Transport).CloseIdleConnections()
				client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
					var q Request
					must(t, decode(r.Header.Get("X-Safe"), &q))
					if i == 1 && (q.Selector == job.ID || q.Offer != nil && q.Offer.Run == job.ID || len(q.Skip) != 0) {
						t.Errorf("sent previous registry's command to new parent: %v", q)
					}
					if i == 0 && fault == "lost-ack" && q.Selector == job.ID {
						return nil, io.ErrUnexpectedEOF
					}
					res, err := transport.RoundTrip(r)
					if i == 0 && fault == "lost-reply" && q.Action == "command" && err == nil {
						res.Body = &droppedReply{ReadCloser: res.Body}
					}
					return res, err
				})
				if i == 1 {
					cfg.Sources["files"] = cfg.Sources["system"]
					_, err = second.queue("", Request{Source: "web/files"})
					must(t, err)
				}
				forward := Sender(cfg)
				if fault == "lost-reply" {
					forward = client.Forward
				}
				app, err := engine.Open(t.Context(), cfg, engine.Options{
					AllowHooks: true, Forward: forward,
					OnEvent: func(ev event.Event) { events = append(events, ev) },
				})
				must(t, err)
				sender := hub{app: app}
				err = sender.step(t.Context(), client)
				must(t, app.Close())
				if i == 0 && fault == "lost-ack" {
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatal(err)
					}
				} else {
					must(t, err)
				}
				if i == 1 {
					second.Lock()
					current := second.data.job("web/files")
					second.Unlock()
					if current.Result == "" {
						t.Fatal("previous registry blocked new commands")
					}
				}
			}
			want := "completed"
			if fault == "lost-ack" {
				want = "failed"
			}
			first.Lock()
			old := first.data.job("web/system")
			first.Unlock()
			b, err := os.ReadFile(log)
			must(t, err)
			if old.ID != job.ID || old.Result != want || string(b) != "before\nafter\nbefore\nafter\n" {
				t.Fatalf("job %v, hooks %q", old, b)
			}
			if len(events) != 2 || events[0].Kind != want || events[1].Kind != want || events[0].Run != job.ID && events[1].Run != job.ID {
				t.Fatal(events)
			}
			if _, err = os.Stat(dir(cfg) + "/command.json"); !os.IsNotExist(err) {
				t.Fatal("journal not cleared", err)
			}
		})
	}
}
