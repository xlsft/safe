package engine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/state"
)

// The parent permits one outstanding candidate per source. Keep its offer
// separate from the last success and from the watcher acknowledgement.
type manualHold struct {
	Offer
	ID     string
	HeldAt time.Time
}

func pendingManual(c *config.Config, name string) (h manualHold, ok bool) {
	raw, err := secret.File(manualPath(c, name)+".hold", true)
	ok = err == nil && json.Unmarshal(raw, &h) == nil && h.Source == name &&
		h.Target == c.Sources[name].Parent && h.ID != "" && runID.MatchString(h.Run)
	return h, ok
}

func recordParentManual(c *config.Config, q Offer, snap repo.Snapshot, err error) {
	switch {
	case err == nil && snap.Reason == "":
		recordManualReceipt(c, q.Source, snap.Completed, snap.Covered())
	case errors.Is(err, ErrHeld) && snap.ID != "" && !snap.Completed.IsZero():
		if old, ok := pendingManual(c, q.Source); ok && old.HeldAt.After(snap.Completed) {
			return
		}
		data, _ := json.Marshal(manualHold{q, snap.ID, snap.Completed})
		if state.Write(c, manualPath(c, q.Source)+".hold", data, false) != nil {
			slog.Warn("could not record manual hold for alert recovery", "source", q.Source)
		}
	}
}

// Probes only update the manual checkpoint. The scheduler evaluates the
// decision against the current tick, including any intervening missed run.
func (a *App) probeManual(ctx context.Context, c *config.Config, h manualHold) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if a.opts.Forward == nil || a.acquireWorker(ctx) != nil {
		return
	}
	h.Probe = true
	snap, err := a.opts.Forward(ctx, h.Offer, nil)
	<-a.available
	if snap.Run != h.Run || snap.ID != h.ID {
		return
	}
	release, e := state.Lock(c.Runtime.State, "run-"+h.Source, true)
	if e != nil {
		return
	}
	defer release()
	if current, ok := pendingManual(c, h.Source); !ok || current.Run != h.Run {
		return
	}
	switch {
	case err == nil && snap.Reason == "" && !snap.Completed.Before(h.HeldAt):
		recordManualReceipt(c, h.Source, snap.Completed, h.HeldAt)
		if _, covered, ok := readManual(c, h.Source); !ok || covered.Before(h.HeldAt) {
			return
		}
	case errors.Is(err, repo.ErrRejected), errors.Is(err, repo.ErrRetired):
	default:
		return
	}
	_ = os.Remove(manualPath(c, h.Source) + ".hold")
}
