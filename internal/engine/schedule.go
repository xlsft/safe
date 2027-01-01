package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
	local "github.com/xlsft/safe/internal/state"
)

func (a *App) Reload(ctx context.Context, next *config.Config) error {
	fresh, e := Open(ctx, next, a.opts)
	if e != nil {
		return e
	}
	defer fresh.Close()
	next = fresh.activeConfig()
	old := a.activeConfig()
	if (old.Share == nil) != (next.Share == nil) {
		return errors.New("starting or stopping the download listener requires restart")
	}
	if !reflect.DeepEqual(old.Node, next.Node) || !reflect.DeepEqual(old.Receive, next.Receive) || old.Runtime.State != next.Runtime.State || old.Runtime.Cache != next.Runtime.Cache || old.Limits.Concurrency != next.Limits.Concurrency || old.Limits.Bandwidth != next.Limits.Bandwidth || !reflect.DeepEqual(old.Metrics, next.Metrics) || old.Keychain != next.Keychain || !reflect.DeepEqual(old.Recovery, next.Recovery) {
		return errors.New("runtime paths, listener or trust settings require restart")
	}
	for name, v := range old.Stores {
		if w, ok := next.Stores[name]; ok && (w.Repository.Deduplication != v.Repository.Deduplication || w.S3.Bucket != v.S3.Bucket || w.S3.Prefix != v.S3.Prefix || w.S3.Profile != v.S3.Profile) {
			return errors.New("store migration required")
		}
	}
	if e := a.checkReloadCleanup(old, next); e != nil {
		return e
	}
	if next.Recovery != nil {
		if _, e = fresh.ExportRecovery(ctx); e != nil {
			a.emit(event.Event{Kind: "recovery_failed"})
			return e
		}
	} else {
		// Recovery export already opens every store. Without it, verify new
		// access settings before swapping in a potentially unusable plan.
		for name, store := range next.Stores {
			previous, ok := old.Stores[name]
			if ok && previous.Repository.Identity == store.Repository.Identity && previous.S3.Credentials == store.S3.Credentials {
				continue
			}
			if _, e = fresh.repository(ctx, next, name, nil); e != nil {
				return fmt.Errorf("reload store %q: %w", name, e)
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// A run may have left a journal while we were checking the stores.
	if e := a.checkReloadCleanup(a.cfg, next); e != nil {
		return e
	}
	for name, source := range a.cfg.Sources {
		if !metricRoute(next, name, source) {
			a.metrics.forgetRoute(name)
		}
	}
	a.cfg = next
	a.pinned = fresh.pinned
	return nil
}

func (a *App) checkReloadCleanup(old, next *config.Config) error {
	// Keep pending cleanup reachable even if a source is removed or replaced.
	for name := range old.Sources {
		if _, ok := next.Sources[name]; !ok {
			if e := requireCleanupDone(next, name); e != nil {
				return fmt.Errorf("cannot remove source %q: %w", name, e)
			}
		}
	}
	for name, source := range next.Sources {
		if _, active := a.runningCleanup.Load(name); active && source.Server != nil {
			// The running capture owns its original cleanup command.
			continue
		}
		if _, e := readCleanup(cleanupPath(next, name), source.Server); e != nil && !os.IsNotExist(e) {
			return fmt.Errorf("reload source %q: %w", name, e)
		}
	}
	return nil
}

// Keep each job's store at admission, even if a reload moves its source.
type storeUse struct {
	name      string
	exclusive bool
}

func scheduledStore(c *config.Config, key string) storeUse {
	if source, ok := strings.CutPrefix(key, "run-"); ok {
		return storeUse{name: c.Sources[source].To}
	}
	return storeUse{name: strings.TrimPrefix(key, "verify-"), exclusive: true}
}

func (want storeUse) conflicts(running map[string]storeUse) bool {
	for _, use := range running {
		if want.name == use.name && (want.exclusive || use.exclusive) {
			return true
		}
	}
	return false
}

func (a *App) Serve(parent context.Context) error {
	return ServeWithReady(parent, a, nil)
}

// ServeWithReady closes ready after startup recovery, before the first
// scheduling pass. On startup failure only the return value is signaled.
func ServeWithReady(parent context.Context, a *App, ready chan<- struct{}) error {
	c := a.activeConfig()
	unlock, e := local.Lock(c.Runtime.State, "scheduler", true)
	if e != nil {
		return e
	}
	defer unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(a.life, cancel)
	defer stop()
	// Hold the scheduler lock until workers finish their independent cleanup.
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	// Finishing a previous run must not depend on the free space needed
	// to admit new jobs or on starting the metrics listener.
	for name := range c.Sources {
		if _, e := os.Stat(cleanupPath(c, name)); e == nil {
			timeout, done := context.WithTimeout(ctx, 2*time.Minute)
			e = a.Cleanup(timeout, name)
			done()
			if e != nil {
				a.emit(event.Event{Source: name, Kind: "cleanup_failed"})
			}
		}
	}
	if e := local.Reclaim(c); e != nil {
		return e
	}
	if e := local.CheckDisk(c); e != nil {
		return e
	}
	if c.Metrics != nil {
		l, e := net.Listen("tcp", c.Metrics.Listen)
		if e != nil {
			return e
		}
		srv := http.Server{Handler: a.Metrics(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
		defer srv.Close()
		go srv.Serve(l)
	}
	if c.Recovery != nil {
		if _, e = a.ExportRecovery(ctx); e != nil {
			a.emit(event.Event{Kind: "recovery_failed"})
			a.flushStartup(ctx, c)
			return e
		}
	}
	if ready != nil {
		close(ready)
	}
	wg.Go(func() { a.watchManualMetrics(ctx) })
	running := map[string]storeUse{}
	retryAt := map[string]time.Time{}
	ticks := map[string]*schedule.Tick{}
	resuming := map[string]bool{}
	reviewAt := map[string]time.Time{}
	manualAt := map[string]time.Time{}
	type result struct {
		manual bool
		k      string
		snap   repo.Snapshot
		err    error
	}
	results := make(chan result, c.Limits.Concurrency)
	var previous *config.Config
	var halt func()
	defer func() {
		if halt != nil {
			halt()
		}
	}()
	beat := time.NewTicker(time.Second)
	defer beat.Stop()
	for {
		c = a.activeConfig()
		loc, _ := time.LoadLocation(c.Runtime.Timezone)
		now := time.Now().In(loc)
		if previous != c {
			if halt != nil {
				halt()
			}
			halt = a.startAdapters(ctx, c)
			if c.Metrics != nil {
				plan := c
				wg.Go(func() { a.refresh(ctx, plan) })
			}
			previous = c
		}
		jobs := map[string]config.Schedule{}
		for name, s := range c.Sources {
			jobs["run-"+name] = s.Schedule
		}
		for name, v := range c.Stores {
			if v.Verify != nil {
				jobs["verify-"+name] = v.Verify.Schedule
			}
		}
		var ready []*schedule.Tick
		manual := map[string]manualHold{}
		for k, s := range jobs {
			t := ticks[k]
			_, active := running[k]
			if t == nil || !active && !t.Unconfirmed && !t.Matches(s, c.Runtime.Timezone) {
				t, e = schedule.Load(c, k, s, now)
				if e != nil {
					return e
				}
				ticks[k] = t
				resuming[k] = !t.Due.IsZero() && !t.BeforeCapture
				delete(reviewAt, k)
				// Older journals only recorded the first missed occurrence.
				// Only use its receipt if no later interval was also missed.
				if strings.HasPrefix(k, "run-") && t.LastAttempt == "" && !t.Missed.IsZero() && t.Due.IsZero() {
					last := *t
					last.Next, last.Due = t.Missed, t.Missed
					if last.Advance(s, t.Missed.In(loc)) == nil && last.Next.Equal(t.Next) {
						t.LastAttempt = last.ID()
						t.ReviewRun = t.LastAttempt
					}
				}
				delete(retryAt, k)
			}
			if !active && a.recoverManual(c, t) {
				if e = t.Save(c); e != nil {
					return e
				}
			}
			// Check an eligible manual hold before expiring the incident.
			// Never defer an upcoming capture for a manual review.
			if name, ok := strings.CutPrefix(k, "run-"); ok && !active && c.Sources[name].Parent != "" &&
				!manualAt[k].After(now) && !t.AlertDue().After(now) &&
				(t.Next.After(now) || retryAt[k].After(now)) {
				if h, ok := pendingManual(c, name); ok && !h.HeldAt.Before(t.AlertDue()) {
					if manualAt[k].IsZero() {
						manualAt[k] = now
					}
					manual[k] = h
					ready = append(ready, t)
					continue
				}
			}
			// A crash can leave Due behind after publication. Let the Run
			// lookup resolve it before testing the deadline.
			// While a backup runs its final reply may arrive after the
			// deadline. Judge the receipt's timestamp when that happens.
			reconciling := resuming[k] || t.Unconfirmed
			expired := false
			if reconciling && !retryAt[k].IsZero() && !t.Alert {
				// Once a lookup has failed, later intervals can still expire.
				// Leave the original Due intact for the next receipt lookup.
				later := *t
				later.Missed = time.Time{}
				if e = later.Advance(s, t.Due.In(loc)); e != nil {
					return e
				}
				if a.expire(c, &later, now) {
					t.Alert, t.Missed = true, later.Next
					expired = true
				}
			} else if !reconciling && t.ReviewRun != "" && (!active || t.Due.IsZero()) {
				// The old candidate may have been approved during an outage,
				// but it cannot satisfy the next occurrence. Only a capture
				// of that occurrence can still have a timely reply in flight.
				later := *t
				later.Missed = t.Next
				if a.expire(c, &later, now) {
					later.LastAttempt, later.ReviewRun = "", ""
					*t, expired = later, true
				}
			} else if !active && !reconciling && !t.Alert {
				expired = a.expire(c, t, now)
			}
			if expired {
				if e = t.Save(c); e != nil {
					return e
				}
			}
			// Recheck the specific candidate before its deadline and after
			// external review. Never let a probe postpone the next backup.
			if t.ReviewRun != "" && t.Due.IsZero() && (t.Next.After(now) || !reviewAt[k].After(now)) {
				if !active && !reviewAt[k].After(now) {
					// A first probe becomes eligible when the hold is known.
					// Remember that instant even if all workers are busy.
					if reviewAt[k].IsZero() {
						reviewAt[k] = now
					}
					ready = append(ready, t)
				}
				continue
			}
			if t.Next.After(now) || active {
				continue
			}
			if t.Due.IsZero() {
				t.Due = t.Next
				// A restart while queued must still check the original
				// deadline. No receipt can exist before admission.
				t.BeforeCapture = strings.HasPrefix(k, "run-")
				if e = t.Save(c); e != nil {
					return e
				}
			}
			ready = append(ready, t)
		}
		// Count waiting time from eligibility. Retrying a probe must not
		// put it ahead of jobs that were ready during its backoff.
		eligible := func(t *schedule.Tick) time.Time {
			if _, ok := manual[t.Key]; ok {
				return manualAt[t.Key]
			}
			if t.Due.IsZero() {
				return reviewAt[t.Key]
			}
			if retryAt[t.Key].After(t.Due) {
				return retryAt[t.Key]
			}
			return t.Due
		}
		sort.Slice(ready, func(i, j int) bool {
			left, right := eligible(ready[i]), eligible(ready[j])
			if left.Equal(right) {
				if ready[i].Due.IsZero() != ready[j].Due.IsZero() {
					return !ready[i].Due.IsZero()
				}
				return ready[i].Key < ready[j].Key
			}
			return left.Before(right)
		})
		// A queued verification must eventually drain earlier shared users.
		waiting := map[string]bool{}
		queued := len(ready)
		var worker chan struct{}
		var waitingCapture func() error
	admit:
		for _, t := range ready {
			if len(running) >= c.Limits.Concurrency {
				break
			}
			if _, checking := manual[t.Key]; !checking && retryAt[t.Key].After(now) {
				continue
			}
			use := scheduledStore(c, t.Key)
			if dest := t.Destination(); dest.Store != "" || dest.Parent != "" {
				use.name = dest.Store
			}
			if waiting[use.name] || use.conflicts(running) {
				waiting[use.name] = true
				continue
			}
			if h, ok := manual[t.Key]; ok {
				k := t.Key
				running[k] = use
				queued--
				plan, deadline := c, t.Next
				if !deadline.After(now) {
					deadline = retryAt[k]
				}
				wg.Go(func() {
					bounded, stop := context.WithDeadline(ctx, deadline)
					defer stop()
					a.probeManual(bounded, plan, h)
					select {
					case results <- result{k: k, manual: true}:
					case <-ctx.Done():
					}
				})
				continue
			}
			k, id, unconfirmed := t.Key, t.ID(), t.Unconfirmed
			review := t.Due.IsZero()
			if review {
				id = t.ReviewRun
			}
			plan := c.Clone()
			name, backup := strings.CutPrefix(k, "run-")
			source, available := t.Source(plan)
			current := plan.Sources[name]
			capture := backup && available && !unconfirmed && !review &&
				source.To == current.To && source.Parent == current.Parent
			start := func() error {
				// Once admitted a crash may leave a published receipt.
				if t.BeforeCapture {
					t.BeforeCapture = false
					if err := t.Save(plan); err != nil {
						if capture {
							<-a.available
						}
						return err
					}
				}
				running[k] = use
				queued--
				wg.Go(func() {
					var err error
					var snap repo.Snapshot
					switch {
					case !backup:
						timeout, _ := time.ParseDuration(plan.Limits.Timeout)
						err = a.verify(ctx, strings.TrimPrefix(k, "verify-"), false, timeout)
					case !available:
						err = ErrUnconfirmed
					case unconfirmed:
						snap, err = a.resolveOccurrence(ctx, plan, name, id, source)
					case capture:
						snap, err = a.executeAdmitted(ctx, plan, name, id, source, nil)
					default:
						// Never start a capture with an obsolete destination.
						snap, err = a.probe(ctx, plan, name, id, source)
					}
					select {
					case results <- result{k: k, snap: snap, err: err}:
					case <-ctx.Done():
					}
				})
				return nil
			}
			if capture {
				// Manual and incoming runs share this pool. Wait alongside
				// the ticker so deadlines remain live until admission.
				select {
				case a.available <- struct{}{}:
				default:
					worker, waitingCapture = a.available, start
					break admit
				}
			}
			if e = start(); e != nil {
				return e
			}
		}
		a.metrics.record("safe_runs_queued", float64(queued), false)
		select {
		case <-ctx.Done():
			return nil
		case <-beat.C:
		case worker <- struct{}{}:
			if e = waitingCapture(); e != nil {
				return e
			}
		case res := <-results:
			res.err = publicationResult(res.err)
			delete(running, res.k)
			t := ticks[res.k]
			if res.manual {
				now := time.Now()
				next := now.Add(5 * time.Second)
				name := strings.TrimPrefix(res.k, "run-")
				timeout, _ := time.ParseDuration(c.Sources[name].Limits.Timeout)
				// A decision before the deadline can still prevent expiry.
				if deadline := t.AlertDue().Add(timeout); !t.Alert && deadline.After(now) && deadline.Before(next) {
					next = deadline
				}
				manualAt[res.k] = next
				continue
			}
			s, ok := jobs[res.k]
			if !ok {
				delete(ticks, res.k)
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			if t.Due.IsZero() {
				before := *t
				reviewAt[res.k] = a.reviewResult(c, t, res.snap, res.err)
				if before != *t {
					if e = t.Save(c); e != nil {
						return e
					}
				}
				continue
			}
			if errors.Is(res.err, ErrUnconfirmed) {
				// Persist before the first read-only probe. A transport error
				// during that probe must never re-enable capture for this ID.
				if !t.Unconfirmed {
					t.Unconfirmed = true
					if e = t.Save(c); e != nil {
						return e
					}
					delete(retryAt, res.k)
				} else {
					retryAt[res.k] = time.Now().Add(5 * time.Second)
				}
				continue
			}
			if errors.Is(res.err, local.ErrBusy) || errors.Is(res.err, ErrParentOffline) {
				// Preserve the original deadline across restarts. A failed
				// admission cannot rule out publication by an earlier process.
				if !resuming[res.k] && !t.Unconfirmed && strings.HasPrefix(res.k, "run-") {
					t.BeforeCapture = true
					if e = t.Save(c); e != nil {
						return e
					}
				}
				delay := time.Second
				if errors.Is(res.err, ErrParentOffline) {
					delay = 30 * time.Second
				}
				retryAt[res.k] = time.Now().Add(delay)
				continue
			}
			anchor := time.Now().In(loc)
			covered := res.snap.Covered()
			if (res.err == nil || resuming[res.k] || t.Unconfirmed) && res.snap.Run == t.ID() &&
				!covered.IsZero() && covered.Before(anchor) {
				// Approval and delivery can both happen after the next
				// occurrence. Only coalesce through the original receipt.
				anchor = covered.In(loc)
				if anchor.Before(t.Due) {
					anchor = t.Due.In(loc)
				}
			}
			t.Unconfirmed = false
			delete(resuming, res.k)
			delete(reviewAt, res.k)
			t.ReviewRun = ""
			if res.err != nil {
				slog.Warn("scheduled operation failed", "job", res.k)
				t.LastAttempt = t.ID()
				if errors.Is(res.err, ErrHeld) {
					t.ReviewRun = res.snap.Run
				}
				if t.Missed.IsZero() {
					t.Missed = t.Due
				}
			} else if !covered.Before(t.Missed) {
				// An older receipt cannot close a later missed interval.
				a.recoverTick(c, t, res.snap.Completed)
			}
			delete(retryAt, res.k)
			if e = t.Advance(s, anchor); e != nil {
				return e
			}
			t.Due = time.Time{}
			if e = t.Save(c); e != nil {
				return e
			}
		}
	}
}

func (a *App) reviewResult(c *config.Config, t *schedule.Tick, snap repo.Snapshot, err error) time.Time {
	now := time.Now()
	if errors.Is(err, ErrUnconfirmed) {
		return now.Add(5 * time.Second)
	}
	if !errors.Is(err, ErrHeld) {
		// An unresolved candidate can block a later scheduled capture.
		// Its eventual approval only satisfies its own occurrence.
		if err == nil && snap.Run == t.LastAttempt {
			a.recoverTick(c, t, snap.Completed)
		}
		t.ReviewRun = ""
		return time.Time{}
	}
	a.expire(c, t, now)
	next := now.Add(30 * time.Second)
	timeout, _ := time.ParseDuration(c.Sources[strings.TrimPrefix(t.Key, "run-")].Limits.Timeout)
	if t.Next.After(now) && t.Next.Before(next) {
		next = t.Next
	}
	if deadline := t.AlertDue().Add(timeout).Add(time.Nanosecond); !t.Alert && deadline.Before(next) {
		return deadline
	}
	return next
}

func (a *App) recoverTick(c *config.Config, t *schedule.Tick, completed time.Time) {
	a.expire(c, t, completed)
	if t.Alert {
		a.emit(event.Event{Source: strings.TrimPrefix(t.Key, "run-"), Kind: "recovered"})
		t.Alert = false
	}
	t.Missed, t.LastAttempt = time.Time{}, ""
}

// Report a missed deadline even during an open incident. A later miss
// supersedes the older review, but must not emit a second expiry event.
func (a *App) expire(c *config.Config, t *schedule.Tick, at time.Time) bool {
	name, ok := strings.CutPrefix(t.Key, "run-")
	if !ok {
		return false
	}
	timeout, _ := time.ParseDuration(c.Sources[name].Limits.Timeout)
	if !at.After(t.AlertDue().Add(timeout)) {
		return false
	}
	if !t.Alert {
		a.emit(event.Event{Source: name, Kind: "expired"})
		t.Alert = true
	}
	return true
}

// Drain cancelled deliveries before a replacement worker inspects the
// outbox. A request in flight temporarily owns a provisional retry deadline.
func (a *App) startAdapters(ctx context.Context, c *config.Config) func() {
	var wg sync.WaitGroup
	child, stop := context.WithCancel(ctx)
	for name := range c.Integrations {
		wg.Go(func() { a.deliver(child, name) })
	}
	return func() { stop(); wg.Wait() }
}
