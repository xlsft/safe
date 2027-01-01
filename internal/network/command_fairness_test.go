package network

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/xlsft/safe/internal/engine"
)

func TestCommandSlowPending(t *testing.T) {
	vault, client, cfg, log := commandPair(t)
	cfg.Sources["files"] = cfg.Sources["system"]
	a, err := engine.Open(t.Context(), cfg, engine.Options{AllowHooks: true, Forward: client.Forward})
	must(t, err)
	defer a.Close()
	sender := hub{app: a}
	transport := client.http.Transport
	var expire context.CancelFunc
	blocked := true
	client.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		if q.Action == "command" && q.Offer.Source == "system" {
			r.Body = &incompleteCommand{ReadCloser: r.Body}
		}
		if q.Action == "probe" && blocked {
			if expire == nil {
				r.Body.Close()
				return nil, io.ErrUnexpectedEOF
			}
			if q.Offer.Source == "files" {
				// Exhaust this iteration's budget without sleeping 15 seconds.
				expire()
				r.Body.Close()
				return nil, r.Context().Err()
			}
		}
		res, err := transport.RoundTrip(r)
		if q.Action == "command" && err == nil {
			res.Body = &droppedReply{ReadCloser: res.Body}
		}
		return res, err
	})
	old, err := vault.queue("", Request{Source: "web/system"})
	must(t, err)
	must(t, sender.step(t.Context(), client))
	_, err = vault.queue("", Request{Source: "web/files"})
	must(t, err)
	must(t, sender.step(t.Context(), client))
	for range 2 {
		var ctx context.Context
		ctx, expire = context.WithCancel(t.Context())
		err = sender.step(ctx, client)
		expire()
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, engine.ErrUnconfirmed) {
			t.Fatal(err)
		}
	}
	vault.Lock()
	current := vault.data.job("web/system")
	vault.Unlock()
	if current.ID != old.ID || current.Result != "failed" {
		t.Fatal("slow files probe starved system", current)
	}
	blocked = false
	must(t, sender.step(t.Context(), client))
	if _, err = os.Stat(dir(cfg) + "/command.json"); !os.IsNotExist(err) {
		t.Fatal("journal not cleared", err)
	}
	fresh, err := vault.queue("", Request{Source: "web/system"})
	must(t, err)
	if fresh.ID == old.ID {
		t.Fatal("failed command still pending")
	}
	b, err := os.ReadFile(log)
	must(t, err)
	if string(b) != "before\nafter\nbefore\nafter\n" {
		t.Fatalf("hooks %q", b)
	}
}
