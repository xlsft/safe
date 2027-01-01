package engine

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/state"
	"github.com/xlsft/safe/internal/transport/s3client"
)

// Probe checks a journaled Run without starting a capture, even if the receiver
// has no receipt. A failed read is not evidence that publication failed.
func (a *App) Probe(ctx context.Context, name, run string) (repo.Snapshot, error) {
	c := a.Config()
	return a.probe(ctx, c, name, run, c.Sources[name])
}

func (a *App) probe(ctx context.Context, c *config.Config, name, run string, s config.Source) (repo.Snapshot, error) {
	if _, ok := c.Sources[name]; !ok || !runID.MatchString(run) {
		return repo.Snapshot{}, ErrUnconfirmed
	}
	snap, err := a.lookupReceipt(ctx, c, name, run, s, false)
	snap, err = probeResult(run, snap, err)
	if err == nil && s.Parent != "" && snap.Reason == "" && ctx.Value(commandResultKey{}) == nil {
		a.parentMetric(name, s, snap.Completed, &snap)
	}
	return snap, err
}

func probeResult(run string, snap repo.Snapshot, err error) (repo.Snapshot, error) {
	switch {
	case err == nil, errors.Is(err, ErrHeld):
		if snap.Run != run {
			return repo.Snapshot{}, ErrUnconfirmed
		}
	case errors.Is(err, repo.ErrMissing), errors.Is(err, repo.ErrRejected), errors.Is(err, repo.ErrRetired):
	default:
		return repo.Snapshot{}, errors.Join(ErrUnconfirmed, err)
	}
	return snap, err
}

// ResolveOccurrence reports the first terminal outcome after ErrUnconfirmed.
// Ordinary replays and review checks use Probe, which never emits events.
func (a *App) ResolveOccurrence(ctx context.Context, name, run string) (repo.Snapshot, error) {
	c := a.Config()
	return a.resolveOccurrence(ctx, c, name, run, c.Sources[name])
}

func (a *App) resolveOccurrence(ctx context.Context, c *config.Config, name, run string, s config.Source) (repo.Snapshot, error) {
	start := time.Now()
	snap, err := a.probe(ctx, c, name, run, s)
	if err == nil && ctx.Value(commandResultKey{}) != nil {
		// Legacy command journals did not persist the original offer.
		err = recordCommandProbe(c, name, s.Parent, snap)
	}
	if !errors.Is(err, ErrUnconfirmed) {
		a.terminal(ctx, name, s, run, snap, err, start)
	}
	return snap, err
}

func (a *App) lookupReceipt(ctx context.Context, c *config.Config, name, run string, s config.Source, unbound bool) (repo.Snapshot, error) {
	if err := a.acquireWorker(ctx); err != nil {
		return repo.Snapshot{}, err
	}
	defer func() { <-a.available }()
	timeout, _ := time.ParseDuration(s.Limits.Timeout)
	ctx, cancel := context.WithTimeout(s3client.WithRetries(ctx, *s.Limits.Retries), timeout)
	defer cancel()
	stop := context.AfterFunc(a.life, cancel)
	defer stop()
	if s.Parent != "" {
		if a.opts.Forward == nil {
			return repo.Snapshot{}, ErrUnconfirmed
		}
		q := offer(name, run, s)
		q.Probe = true
		return a.opts.Forward(ctx, q, nil)
	}
	unlock, err := lockStore(c, s.To, false)
	if err != nil {
		return repo.Snapshot{}, err
	}
	defer unlock()
	release, err := state.Lock(c.Runtime.State, "run-"+name, true)
	if err != nil {
		return repo.Snapshot{}, err
	}
	defer release()
	r, err := a.repository(ctx, c, s.To, limiter(s.Limits.Bandwidth))
	if err != nil {
		// A missing store descriptor must not be interpreted as a missing run.
		return repo.Snapshot{}, ErrUnconfirmed
	}
	if unbound {
		if _, err := os.Lstat(publicationPath(c, r, name)); !os.IsNotExist(err) {
			return repo.Snapshot{}, ErrUnconfirmed
		}
		// The parent may have been offline before the first admission.
		// Only confirm absence on an empty source. Never expose receipts
		// or update checkpoints if a previous binding was lost.
		_, _, pins, err := readCheckedHistory(ctx, c, r, name)
		if err != nil || pins.sources[name] != nil {
			return repo.Snapshot{}, ErrUnconfirmed
		}
		if _, err := r.Outcome(ctx, name, run); err == repo.ErrMissing {
			// A binding may have appeared while waiting for the lock.
			if _, err = os.Lstat(policyPath(c, name)); os.IsNotExist(err) {
				return repo.Snapshot{}, repo.ErrMissing
			}
		}
		return repo.Snapshot{}, ErrUnconfirmed
	}
	rows, held, pins, err := checkedRunHistory(ctx, c, r, name, run)
	if err != nil {
		return repo.Snapshot{}, errors.Join(ErrUnconfirmed, err)
	}
	if pending, e := pendingPublication(ctx, c, r, name, rows, held); e != nil || pending != nil {
		return repo.Snapshot{}, ErrUnconfirmed
	}
	snap, err := pins.outcome(ctx, c, r, name, run)
	if err == nil && snap.Reason != "" {
		return snap, ErrHeld
	}
	if err == nil || errors.Is(err, repo.ErrRejected) || errors.Is(err, repo.ErrRetired) {
		a.metricHistory(name, s, rows, len(held))
	}
	return snap, err
}

// A direct GET may see a publication that LIST still omits. Preserve the
// authenticated receipt, but wait for consistent history before confirming it.
func (p receiptPins) outcome(ctx context.Context, c *config.Config, r *repo.Repo, name, run string) (repo.Snapshot, error) {
	s, err := r.Outcome(ctx, name, run)
	// A missing receipt is permission to capture only when the history
	// scan also found nothing. Never downgrade an approval to its old hold.
	if s.ID != "" || errors.Is(err, repo.ErrMissing) {
		if p.commitID != "" && (p.commitID != s.ID || s.Reason != "") ||
			p.holdID != "" && p.holdID != s.ID ||
			p.rejected && !errors.Is(err, repo.ErrRejected) {
			return repo.Snapshot{}, errors.Join(ErrUnconfirmed, repo.ErrCorrupt)
		}
	}
	seen := p.commitID
	if s.Reason != "" {
		seen = p.holdID
	}
	if s.ID != "" && seen == "" {
		p.observe(s)
		if errors.Is(err, repo.ErrRejected) {
			p.reject(s)
		}
		return repo.Snapshot{}, errors.Join(ErrUnconfirmed, p.save(c))
	}
	if err == nil && s.Reason == "" {
		s.HeldAt = p.heldAt
	}
	return s, err
}

// ResolveCommand probes the offer saved before the first hook. The source
// may have been renamed, removed or redirected since that admission.
func ResolveCommand(ctx context.Context, a *App, q Offer) error {
	start := time.Now()
	if a.opts.Forward == nil || a.acquireWorker(ctx) != nil {
		return ErrUnconfirmed
	}
	q.Probe = true
	snap, err := a.opts.Forward(ctx, q, nil)
	<-a.available
	snap, err = probeResult(q.Run, snap, err)
	if err == nil {
		err = recordCommandProbe(a.activeConfig(), q.Source, q.Target, snap)
	}
	if !errors.Is(err, ErrUnconfirmed) {
		a.terminal(ctx, q.Source, config.Source{Parent: q.Target}, q.Run, snap, err, start)
	}
	return err
}
