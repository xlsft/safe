package network

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
	"github.com/xlsft/safe/internal/state"
)

func (c *Client) request(ctx context.Context, q Request, body io.Reader) (*http.Response, error) {
	r, e := http.NewRequestWithContext(ctx, "POST", c.URL+"/v1", body)
	if e != nil {
		return nil, e
	}
	r.Header.Set("X-Safe", encode(q))
	return c.http.Do(r)
}
func check(out Reply, e error) (Reply, error) {
	if e != nil {
		return Reply{}, e
	}
	switch out.Error {
	case "":
		return out, nil
	case "unconfirmed":
		return out, engine.ErrUnconfirmed
	case "missing":
		return out, repo.ErrMissing
	case "rejected":
		return out, repo.ErrRejected
	case "retired":
		return out, repo.ErrRetired
	case "busy":
		return out, state.ErrBusy
	case "held":
		return out, engine.ErrHeld
	case denied.Error():
		return out, denied
	default:
		return out, errors.New(out.Error)
	}
}
func (c *Client) Do(ctx context.Context, q Request, dst io.Writer) (Reply, error) {
	res, e := c.request(ctx, q, nil)
	if e != nil {
		return Reply{}, e
	}
	defer res.Body.Close()
	var out Reply
	if res.StatusCode == 200 && res.Header.Get("Content-Type") == "application/x-tar" {
		if q.Action != "read" || dst == nil || res.ContentLength <= 0 {
			return Reply{}, denied
		}
		if header := res.Header.Get("X-Safe-Omitted"); header != "" {
			var counts engine.Omissions
			if decode(header, &counts) != nil || counts.Hardlinks < 0 || counts.Symlinks < 0 || counts.Special < 0 {
				return Reply{}, denied
			}
			out.Omitted = &counts
		}
		_, e = io.CopyN(dst, res.Body, res.ContentLength)
		return out, e
	}
	e = json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&out)
	return check(out, e)
}

// Forward waits for a slot and an explicit ready frame before executing
// either hook. An early result (such as a replay) skips capture entirely.
func (c *Client) Forward(ctx context.Context, q engine.Offer, send engine.Capture) (repo.Snapshot, error) {
	in, out := io.Pipe()
	defer out.Close()
	save, _ := ctx.Value(commandKey{}).(func(engine.Offer) error)
	action := "upload"
	if q.Probe {
		action = "probe"
	} else if save != nil {
		action = "command"
	}
	res, e := c.request(ctx, Request{Action: action, Offer: &q}, in)
	if e != nil {
		return repo.Snapshot{}, errors.Join(engine.ErrParentOffline, e)
	}
	defer res.Body.Close()
	dec := json.NewDecoder(io.LimitReader(res.Body, 1<<20))
	var reply Reply
	if e = dec.Decode(&reply); e != nil {
		return repo.Snapshot{}, errors.Join(engine.ErrParentOffline, e)
	}
	if reply.Ready {
		if q.Probe {
			return repo.Snapshot{}, repo.ErrCorrupt
		}
		if save != nil {
			if e = save(q); e != nil {
				return repo.Snapshot{}, e
			}
		}
		if _, e = io.WriteString(out, "SAFE1"); e == nil {
			e = send(func(v repo.Entry, r io.Reader) error { return server.WriteEntry(out, v, r) })
		}
		if e == nil {
			e = binary.Write(out, binary.BigEndian, uint32(0))
		}
		out.CloseWithError(e)
		if e != nil {
			return repo.Snapshot{}, e
		}
		reply = Reply{}
		if e = dec.Decode(&reply); e != nil {
			// The receiver may already have published this occurrence.
			// Reconcile from the receipt without requesting capture again.
			return repo.Snapshot{}, errors.Join(engine.ErrUnconfirmed, e)
		}
	}
	reply, e = check(reply, e)
	if reply.Snapshot == nil {
		if e == nil {
			e = repo.ErrCorrupt
		}
		return repo.Snapshot{}, e
	}
	return *reply.Snapshot, e
}

func (h *hub) upload(ctx context.Context, id string, m Member, q engine.Offer, command bool, w http.ResponseWriter, body io.ReadCloser) (Reply, error) {
	slots := h.slots[q.Target]
	if slots == nil {
		return Reply{}, denied
	}
	timeout, _ := time.ParseDuration(h.app.Config().Limits.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return Reply{}, ctx.Err()
	}
	stop := context.AfterFunc(ctx, func() { body.Close() })
	defer stop()
	snap, e := h.app.Receive(ctx, m.Name, id, q, func(add server.Sink) error {
		// The registry may have changed while waiting for a receiver
		// slot, engine worker or repository. Only a live delivery can
		// authorize the sender to start its hooks.
		if command {
			h.Lock()
			job := h.data.job(m.Name + "/" + q.Source)
			h.Unlock()
			if job.ID != q.Run || job.Result != "" || job.RunUntil.IsZero() {
				return denied
			}
		}
		respond(w, Reply{Ready: true}, nil)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return err
		}
		return server.Receive(body, q.Kind == "s3", func(v repo.Entry, r io.Reader) error {
			if q.Kind == "s3" {
				if v.Kind != "object" || !strings.HasPrefix(string(v.Path), q.Prefix) {
					return repo.ErrCorrupt
				}
			} else if !slices.Contains([]string{"dir", "file", "hardlink", "symlink"}, v.Kind) || v.Kind != "file" && v.Size != 0 {
				return repo.ErrCorrupt
			}
			return add(v, r)
		})
	})
	if errors.Is(e, engine.ErrUnconfirmed) {
		return Reply{Error: "unconfirmed"}, nil
	}
	if q.Probe {
		// Only a receipt lookup can establish an absent or retired run.
		// Keep transport, policy and storage errors distinguishable.
		switch {
		case errors.Is(e, repo.ErrMissing):
			return Reply{Error: "missing"}, nil
		case errors.Is(e, repo.ErrRejected):
			return Reply{Error: "rejected", Snapshot: &snap}, nil
		case errors.Is(e, repo.ErrRetired):
			return Reply{Error: "retired", Snapshot: &snap}, nil
		}
		return Reply{Snapshot: &snap}, e
	}
	// The registry and receiver share a process. Record a published result
	// before sending it so a lost response cannot turn it into a failure.
	// If this write fails, the sender acknowledgement or replay can repair it.
	if snap.Run == q.Run && (e == nil || errors.Is(e, engine.ErrHeld)) {
		result := "completed"
		if e != nil {
			result = "held"
		}
		h.Lock()
		err := h.finishLocked(m.Name+"/"+q.Source, q.Run, result)
		h.Unlock()
		if err != nil {
			slog.Warn("could not record published network command")
		}
	}
	return Reply{Snapshot: &snap}, e
}
