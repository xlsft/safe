package network

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
)

func TestNetReviewWithdrawnSource(t *testing.T) {
	for _, scenario := range []string{"published", "interrupted", "legacy", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			vault, client, cfg, log := commandPair(t)
			first, e := vault.queue("", Request{Source: "web/system"})
			must(t, e)
			original := client.http.Transport
			var probes int
			blocked := scenario == "unavailable"
			client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
				var q Request
				must(t, decode(r.Header.Get("X-Safe"), &q))
				if q.Action == "probe" {
					probes++
					if q.Offer.Target != "backup" || q.Offer.Run != first.ID {
						t.Fatal("wrong route", q.Offer)
					}
					if blocked {
						r.Body.Close()
						return nil, errors.New("unavailable")
					}
				}
				drop := q.Action == "command" && q.Offer.Run == first.ID
				if drop && scenario != "published" {
					r.Body = &incompleteCommand{ReadCloser: r.Body}
				}
				res, err := original.RoundTrip(r)
				if err == nil && drop {
					res.Body = &droppedReply{ReadCloser: res.Body}
				}
				return res, err
			})
			var events []event.Event
			open := func() *hub {
				app, e := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: client.Forward, OnEvent: func(ev event.Event) { events = append(events, ev) }})
				must(t, e)
				return &hub{app: app}
			}
			sender := open()
			must(t, sender.step(t.Context(), client))
			must(t, sender.app.Close())
			journal := dir(cfg) + "/command.json"
			if scenario == "legacy" {
				old, _ := json.Marshal(map[string]string{"ID": first.ID, "Source": "system"})
				must(t, os.WriteFile(journal, old, 0600))
			}
			cfg.Sources["files"] = cfg.Sources["system"]
			delete(cfg.Sources, "system")
			sender = open()
			second, e := vault.queue("", Request{Source: "web/files"})
			must(t, e)
			for range 2 {
				if e = sender.step(t.Context(), client); e != nil && !errors.Is(e, engine.ErrUnconfirmed) {
					t.Fatal(e)
				}
			}
			must(t, sender.app.Close())
			vault.Lock()
			current := vault.data.job("web/files")
			vault.Unlock()
			if current.ID != second.ID || current.Result != "completed" {
				t.Fatalf("second command blocked: %v", current)
			}
			if scenario == "legacy" || blocked {
				blocked = false
				cfg.Sources["system"] = cfg.Sources["files"]
				sender = open()
				must(t, sender.step(t.Context(), client))
				must(t, sender.app.Close())
			}
			vault.Lock()
			old := vault.data.job("web/system")
			vault.Unlock()
			want := "failed"
			if scenario == "published" {
				want = "completed"
			}
			if old.ID != first.ID || old.Result != want || probes == 0 || len(events) != 2 {
				t.Fatalf("old %v, probes %d, events %v", old, probes, events)
			}
			b, e := os.ReadFile(log)
			must(t, e)
			if string(b) != "before\nafter\nbefore\nafter\n" {
				t.Fatalf("hooks %q", b)
			}
			if _, e = os.Stat(journal); !os.IsNotExist(e) {
				t.Fatalf("journal not cleared: %v", e)
			}
		})
	}
}

// A pre-upgrade receiver can ignore Skip. A redelivery may neither start
// hooks nor overwrite a different unresolved command in the same journal.
func TestCommandLegacyRedelivery(t *testing.T) {
	_, client, cfg, log := commandPair(t)
	app, e := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: client.Forward})
	must(t, e)
	defer app.Close()
	sender := hub{app: app}
	missing := command{Source: "removed", ID: strings.Repeat("a", 32)}
	current := command{Source: "system", ID: strings.Repeat("b", 32)}
	saved, _ := json.Marshal(commandJournal{command: missing, Pending: []command{current}})
	must(t, os.MkdirAll(dir(cfg), 0700))
	path := dir(cfg) + "/command.json"
	must(t, os.WriteFile(path, saved, 0600))
	var actions []string
	client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		actions = append(actions, q.Action)
		var reply Reply
		switch {
		case q.Action == "probe":
			r.Body.Close()
			reply.Error = "missing"
		case q.Action == "poll" && q.Selector == current.ID && q.Result == "failed":
		case q.Action == "poll" && q.Selector == "":
			reply.ID, reply.Path = missing.ID, missing.Source
		default:
			t.Fatal("unexpected request", q)
		}
		raw, _ := json.Marshal(reply)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
	must(t, sender.step(t.Context(), client))
	if err := sender.step(t.Context(), client); !errors.Is(err, engine.ErrUnconfirmed) {
		t.Fatal(err)
	}
	data, e := os.ReadFile(path)
	must(t, e)
	var left commandJournal
	must(t, json.Unmarshal(data, &left))
	if left.command != missing || len(left.Pending) != 0 || strings.Join(actions, ",") != "probe,poll,poll" {
		t.Fatal(left, actions)
	}
	if _, e = os.Stat(log); !os.IsNotExist(e) {
		t.Fatal("unexpected capture", e)
	}
}
