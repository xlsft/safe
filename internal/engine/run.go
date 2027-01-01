package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/sources/bucket"
	"github.com/xlsft/safe/internal/sources/server"
	local "github.com/xlsft/safe/internal/state"
	"github.com/xlsft/safe/internal/transport"
	"github.com/xlsft/safe/internal/transport/s3client"
)

// ErrUnconfirmed means a final receipt may exist but could not be confirmed.
var ErrUnconfirmed = repo.ErrUnconfirmed

var ErrHeld = errors.New("snapshot on hold")
var errCleanup = errors.New("cleanup")
var errCheckpoint = errors.New("receipt checkpoint failed")

// The caller of Run still needs the local write error. Terminal events,
// scheduled outcomes and peer acknowledgements describe the publication.
func publicationResult(err error) error {
	if !errors.Is(err, errCheckpoint) {
		return err
	}
	if errors.Is(err, ErrHeld) {
		return ErrHeld
	}
	return nil
}

type Plan struct {
	Source, Store, Repository string
	Block                     int64
	Hooks                     bool
}

func (a *App) Plan(ctx context.Context, name string) (Plan, error) {
	c := a.Config()
	s, ok := c.Sources[name]
	if !ok {
		return Plan{}, errors.New("unknown source")
	}
	if s.S3 != nil {
		src, err := s3client.New(ctx, *s.S3, a.resolver(c))
		if err != nil {
			return Plan{}, fmt.Errorf("source %q: %w", name, err)
		}
		if err = bucket.Probe(ctx, src); err != nil {
			return Plan{}, fmt.Errorf("source %q: %w", name, err)
		}
	}
	if s.Server != nil && s.Server.Local {
		access := server.Access{Source: name, Server: *s.Server}
		if err := excludePrivate(c, &access); err != nil {
			return Plan{}, fmt.Errorf("source %q: %w", name, err)
		}
		if err := access.ProbeLocal(ctx); err != nil {
			return Plan{}, fmt.Errorf("source %q: %w", name, err)
		}
	} else if s.Server != nil {
		access := server.Access{Server: *s.Server, Resolve: a.resolver(c)}
		if err := access.ProbeIdentity(); err != nil {
			return Plan{}, fmt.Errorf("source %q: %w", name, err)
		}
	}
	if s.Parent != "" {
		return Plan{Source: name, Store: "parent:" + s.Parent, Hooks: hooks(s)}, nil
	}
	r, e := a.repository(ctx, c, s.To, nil)
	if e != nil {
		return Plan{}, e
	}
	return Plan{name, s.To, r.ID, config.Bytes(r.Config.Repository.Block), hooks(s)}, nil
}
func selection(s config.Source) string {
	var v any
	if b := s.S3; b != nil {
		v = []any{b.Profile, b.Bucket, b.Prefix, b.Include, b.Exclude}
	} else {
		b := s.Server
		// Keep the existing user@host fingerprint for both SSH login forms.
		host := b.Host
		if b.User != "" {
			host = b.User + "@" + host
		}
		v = []any{host, b.Port, b.Root, b.Include, b.Exclude}
	}
	raw, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}
func (a *App) Run(ctx context.Context, name string) (repo.Snapshot, error) {
	return a.run(ctx, name, "")
}
func (a *App) run(ctx context.Context, name, run string) (repo.Snapshot, error) {
	return a.execute(ctx, name, run, nil)
}

func (a *App) acquireWorker(ctx context.Context) error {
	select {
	case a.available <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-a.life.Done():
		return a.life.Err()
	}
}

func (a *App) execute(ctx context.Context, name, run string, in *incoming) (snap repo.Snapshot, err error) {
	return a.executePlan(ctx, a.Config(), name, run, in)
}

func (a *App) executePlan(ctx context.Context, c *config.Config, name, run string, in *incoming) (snap repo.Snapshot, err error) {
	s, ok := c.Sources[name]
	if in != nil {
		s, ok = in.policy.source(c), true
	}
	if !ok {
		return snap, errors.New("unknown source")
	}
	if err := a.acquireWorker(ctx); err != nil {
		return snap, err
	}
	return a.executeAdmitted(ctx, c, name, run, s, in)
}

// executeAdmitted takes ownership of an acquired worker.
func (a *App) executeAdmitted(ctx context.Context, c *config.Config, name, run string, s config.Source, in *incoming) (snap repo.Snapshot, err error) {
	ctx = s3client.WithRetries(ctx, *s.Limits.Retries)
	timeout, _ := time.ParseDuration(s.Limits.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(a.life, cancel)
	defer stop()
	start := time.Now()
	manual := run == ""
	if manual {
		run = repo.Nonce()
	}
	replayed := false
	defer func() {
		<-a.available // A synchronous completion callback may start the next operation.
		if replayed || errors.Is(err, ErrRescan) || errors.Is(err, local.ErrBusy) ||
			errors.Is(err, ErrParentOffline) || errors.Is(err, ErrUnconfirmed) {
			// Only report the first terminal result.
			return
		}
		if errors.Is(err, errCleanup) {
			a.emit(event.Event{Source: name, Kind: "cleanup_failed"})
		}
		a.terminal(ctx, name, s, run, snap, publicationResult(err), start)
	}()
	if e := local.CheckDisk(c); e != nil {
		return snap, e
	}
	if s.Parent != "" {
		release, e := local.Lock(c.Runtime.State, "run-"+name, true)
		if e != nil {
			return snap, e
		}
		defer release()
		snap, replayed, err = a.forward(ctx, c, name, run, s)
		// The watcher supplies a durable ID even for a manual request.
		if (manual || ctx.Value(commandResultKey{}) != nil) && snap.Run == run {
			recordParentManual(c, offer(name, run, s), snap, err)
		}
		return snap, err
	}
	unlock, e := lockStore(c, s.To, false)
	if e != nil {
		return snap, e
	}
	defer unlock()
	release, e := local.Lock(c.Runtime.State, "run-"+name, true)
	if e != nil {
		return snap, e
	}
	defer release()
	limit := limiter(s.Limits.Bandwidth)
	r, e := a.repository(ctx, c, s.To, limit)
	if e != nil {
		return snap, e
	}
	rows, held, pins, e := checkedRunHistory(ctx, c, r, name, run)
	if e != nil {
		return snap, e
	}
	pending, e := pendingPublication(ctx, c, r, name, rows, held)
	if e != nil {
		return snap, e
	}
	if pending != nil {
		if pending.Review {
			return snap, ErrUnconfirmed
		}
		r.Retry = pending
		_, e = r.Commit(ctx, pending.Snapshot, pending.Reason)
		if e != nil {
			// Failure now cannot disprove an earlier PUT.
			return snap, fmt.Errorf("%w: %v", ErrUnconfirmed, e)
		}
		r.Retry = nil
		rows, held, pins, e = checkedRunHistory(ctx, c, r, name, run)
		if e != nil || !slices.Contains(rows, pending.Snapshot) && !slices.Contains(held, pending.Snapshot) {
			return snap, ErrUnconfirmed
		}
		if e = os.Remove(publicationPath(c, r, name)); e != nil {
			return snap, fmt.Errorf("%w: %v", ErrUnconfirmed, e)
		}
	}
	previous, e := pins.outcome(ctx, c, r, name, run)
	if !errors.Is(e, repo.ErrMissing) {
		replayed = previous.ID != ""
		if e == nil && previous.Reason != "" {
			e = ErrHeld
		}
		return previous, e
	}
	a.metricHistory(name, s, rows, len(held))
	if len(held) > 0 {
		return held[0], ErrHeld
	}
	kind := "server"
	if s.S3 != nil {
		kind = "s3"
	}
	var sel string
	if in != nil {
		kind, sel = in.Kind, in.Selection
	} else {
		sel = selection(s)
	}
	var w *repo.Writer
	begin := func() { w = r.Begin(ctx, name, kind, sel, run) }
	last := time.Now()
	add := func(v repo.Entry, rd io.Reader) error {
		if time.Since(last) > time.Second {
			if e := local.CheckDisk(c); e != nil {
				return e
			}
			last = time.Now()
		}
		if s.Server != nil && !s.Server.Local {
			rd = transport.Throttled{Ctx: ctx, R: rd, Wait: a.wait(limit)}
		}
		return w.Add(v, rd)
	}
	if in != nil {
		begin()
		w.SetPrefix(in.Prefix)
		e = in.capture(add)
	} else if s.S3 != nil {
		if e := requireCleanupDone(c, name); e != nil {
			return snap, e
		}
		src, err := s3client.New(ctx, *s.S3, a.resolver(c))
		if err != nil {
			return snap, err
		}
		src.Wait = a.wait(limit)
		e = bucket.RetryScan(ctx, *s.Limits.Retries, func() error {
			begin()
			w.SetPrefix(s.S3.Prefix)
			return bucket.Capture(ctx, src, add)
		})
	} else {
		begin()
		e = a.capture(ctx, c, name, s, add)
	}
	if e != nil {
		return snap, e
	}
	if e = local.CheckDisk(c); e != nil {
		return snap, e
	}
	snap, e = w.Finish()
	if e != nil {
		return snap, e
	}
	reason, e := r.GuardAgainst(ctx, snap, s, rows)
	if e != nil {
		return snap, e
	}
	if len(rows) > 0 {
		snap.Baseline = rows[0].ID
	}
	snap, e = r.Commit(ctx, snap, reason)
	if e != nil {
		return snap, e
	}
	pins.observe(snap)
	if reason != "" {
		a.metricHistory(name, s, rows, 1)
		err = ErrHeld
	} else {
		a.metricHistory(name, s, append([]repo.Snapshot{snap}, rows...), 0)
		if manual {
			recordManual(c, name, snap.Completed)
		}
	}
	if e = pins.save(c); e != nil {
		slog.Error("receipt checkpoint failed after publication", "source", name, "run", run, "snapshot", snap.ID)
		err = errors.Join(err, fmt.Errorf("snapshot %s recorded but %w: %w", snap.ID, errCheckpoint, e))
	}
	return snap, err
}

type commandResultKey struct{}

// DeferCommandResult lets the network watcher persist the terminal outcome
// before counting it. A write failure leaves the journal ready for a probe.
func DeferCommandResult(ctx context.Context) (context.Context, func()) {
	publish := func() {}
	return context.WithValue(ctx, commandResultKey{}, &publish), func() { publish() }
}

func (a *App) terminal(ctx context.Context, name string, source config.Source, run string, snap repo.Snapshot, err error, start time.Time) {
	if publish, ok := ctx.Value(commandResultKey{}).(*func()); ok {
		*publish = func() { a.reportResult(name, source, run, snap, err, start) }
		return
	}
	a.reportResult(name, source, run, snap, err, start)
}

func (a *App) reportResult(name string, source config.Source, run string, snap repo.Snapshot, err error, start time.Time) {
	a.mu.RLock()
	a.metrics.run(name, snap, err, start, metricRoute(a.cfg, name, source))
	a.mu.RUnlock()
	kind := "completed"
	if err != nil {
		kind = "failed"
	}
	if errors.Is(err, ErrHeld) {
		kind = "held"
	}
	a.emit(event.Event{Source: name, Store: source.To, Run: run, Kind: kind, Bytes: snap.LogicalSize(), Reason: snap.Reason})
}

// Older journals contain only the embedded Server fields. A local process
// group is recorded only when we could not confirm that a hook stopped.
type cleanupJournal struct {
	config.Server
	Group int `json:",omitempty"`
}

func cleanupPath(c *config.Config, name string) string {
	return filepath.Join(c.Runtime.State, "cleanup-"+name+".json")
}

// Check under the run lock, including when a bucket replaces a server.
// Receipt lookups for earlier runs can still complete without a capture.
func requireCleanupDone(c *config.Config, name string) error {
	if _, e := os.Stat(cleanupPath(c, name)); !os.IsNotExist(e) {
		return errors.New("outstanding cleanup: run safe cleanup first")
	}
	return nil
}

func readCleanup(path string, v *config.Server) (cleanupJournal, error) {
	var old cleanupJournal
	data, e := secret.File(path, true)
	if e != nil {
		return old, e
	}
	if v == nil || json.Unmarshal(data, &old) != nil || old.Host != v.Host ||
		old.Port != v.Port || old.Local != v.Local || old.User != v.User ||
		!slices.Equal(old.Hooks.After, v.Hooks.After) {
		return old, errors.New("cleanup configuration changed: manual review required")
	}
	return old, nil
}

func retainHookGroup(c *config.Config, path string, v config.Server, err error) error {
	pending, ok := errors.AsType[*server.PendingHook](err)
	if !ok {
		return err
	}
	raw, _ := json.Marshal(cleanupJournal{v, pending.Group})
	return errors.Join(err, local.Write(c, path, raw, false))
}

func (a *App) capture(ctx context.Context, c *config.Config, name string, s config.Source, add server.Sink) (err error) {
	v := *s.Server
	// Reject a known private root before hooks. Resolve mount and link
	// targets again after preparation to account for changes on disk.
	if v.Local {
		for _, p := range append(secret.Paths(c), c.Runtime.State, c.Runtime.Cache) {
			if p != "" && config.Inside(v.Root, p) {
				return fmt.Errorf("refusing to capture private Safe path %s", v.Root)
			}
		}
	}
	if !a.opts.AllowHooks && hooks(s) {
		return errHooksDisabled
	}
	access := server.Access{Source: name, Server: v, Resolve: a.resolver(c), Dir: c.Runtime.State}
	if e := requireCleanupDone(c, name); e != nil {
		return e
	}
	// The journal still covers replacement or removal after this check.
	if err := access.ProbeHooks(ctx); err != nil {
		return err
	}
	if v.Local && hooks(s) {
		access.HookLock, err = local.LockFile(c.Runtime.State, "hook-"+name, true)
		if err != nil {
			return err
		}
		defer access.HookLock.Close()
	}
	if len(v.Hooks.After) > 0 {
		journal := cleanupPath(c, name)
		// The source lock excludes another owner. Mark this capture until
		// after cleanup so reload can distinguish it from an abandoned journal.
		a.runningCleanup.Store(name, struct{}{})
		defer a.runningCleanup.Delete(name)
		raw, _ := json.Marshal(v)
		if e := local.Write(c, journal, raw, true); e != nil {
			return e
		}
		defer func() {
			if _, pending := errors.AsType[*server.PendingHook](err); pending {
				err = fmt.Errorf("%w: %w", errCleanup, retainHookGroup(c, journal, v, err))
				return
			}
			stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			e := retainHookGroup(c, journal, v, access.Hook(stop, v.Hooks.After))
			if e == nil {
				e = os.Remove(journal)
			}
			if e != nil {
				err = errors.Join(err, fmt.Errorf("%w: %w", errCleanup, e))
			}
		}()
	}
	if e := access.Hook(ctx, v.Hooks.Before); e != nil {
		return fmt.Errorf("before: %w", e)
	}
	// A before hook may mount the source. Resolve it only once the tree exists.
	if v.Local {
		if err := excludePrivate(c, &access); err != nil {
			return err
		}
	}
	return access.Capture(ctx, add)
}
func (a *App) Cleanup(ctx context.Context, name string) error {
	c := a.Config()
	s, ok := c.Sources[name]
	if !ok || s.Server == nil || !a.opts.AllowHooks {
		return errors.New("unknown source or hooks disabled")
	}
	unlock, e := local.Lock(c.Runtime.State, "run-"+name, true)
	if e != nil {
		return e
	}
	defer unlock()
	path := cleanupPath(c, name)
	old, e := readCleanup(path, s.Server)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	access := server.Access{Server: *s.Server, Resolve: a.resolver(c), Dir: c.Runtime.State}
	if old.Group != 0 && (old.Group < 2 || server.HookGroupActive(old.Group)) {
		return &server.PendingHook{Group: old.Group}
	}
	if old.Local {
		access.HookLock, e = local.LockFile(c.Runtime.State, "hook-"+name, true)
		if e != nil {
			return e
		}
		defer access.HookLock.Close()
	}
	if e = access.Hook(ctx, s.Server.Hooks.After); e != nil {
		return retainHookGroup(c, path, *s.Server, e)
	}
	return os.Remove(path)
}
func (a *App) Review(ctx context.Context, source, id string, approve bool) error {
	a.mu.RLock()
	c := a.cfg
	a.mu.RUnlock()
	s, ok := lookupSource(c, source)
	if !ok {
		return errors.New("unknown source")
	}
	unlock, e := lockStore(c, s.To, true)
	if e != nil {
		return e
	}
	defer unlock()
	r, e := a.repository(ctx, c, s.To, nil)
	if e != nil {
		return e
	}
	review := reviewedHold{id: id}
	rows, held, pins, e := checkedHistoryFor(ctx, c, r, source, "", &review)
	if e != nil {
		return e
	}
	candidate, e := pendingPublication(ctx, c, r, source, rows, held)
	if e != nil {
		return e
	}
	if candidate != nil {
		if !candidate.Review || candidate.ID != id || candidate.Reject == approve {
			return ErrUnconfirmed
		}
		r.Retry = candidate
	}
	recordApproval := func(decision repo.Snapshot) {
		// Scheduled IDs are 64 hex digits and have their own review probe.
		// Only local manual nonces belong to this scheduler's checkpoint.
		if _, local := c.Sources[source]; local && len(decision.Run) == 32 {
			recordManualReceipt(c, source, decision.Completed, review.completed)
		}
	}
	if review.state != "" {
		if (review.state == "commits") != approve {
			return repo.ErrMissing
		}
		// History already includes the decision. Never rewind a more recent
		// manual checkpoint when replaying an older approval.
		if approve && len(rows) > 0 && rows[0].ID == id {
			recordApproval(rows[0])
		}
		a.metricHistory(source, s, rows, len(held))
		return nil
	}
	decision, e := r.ReviewGuarded(ctx, rows, held, id, approve, func(hold repo.Snapshot) (func(), error) {
		review.completed = hold.Completed
		if approve && !strings.Contains(source, ".") && hold.Selection != selection(s) {
			return nil, errors.New("source configuration changed since hold")
		}
		if approve && s.Server != nil && len(s.Server.Mounts) > 0 {
			if err := r.RequireMounts(ctx, hold, s.Server.Mounts); err != nil {
				return nil, err
			}
		}
		a.mu.RLock()
		if a.cfg != c {
			a.mu.RUnlock()
			return nil, errors.New("configuration reloaded during review")
		}
		return a.mu.RUnlock, nil
	})
	if candidate != nil {
		if e != nil {
			return fmt.Errorf("%w: %v", ErrUnconfirmed, e)
		}
		_ = os.Remove(publicationPath(c, r, source))
	}
	if e != nil {
		return e
	}
	if approve {
		pins.observe(decision)
		recordApproval(decision)
		rows = append([]repo.Snapshot{decision}, rows...)
	} else {
		pins.reject(decision)
	}
	a.metricHistory(source, s, rows, len(held)-1)
	return pins.save(c)
}
