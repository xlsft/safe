package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/secret"
)

type tick struct {
	Key, Revision     string
	Next, Due, Missed time.Time
	Alert             bool
}

func (t tick) id() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(t.Key+t.Revision+t.Due.UTC().String())))
}
func (t tick) save(c *config.Config) error {
	b, e := json.Marshal(t)
	if e != nil {
		return e
	}
	return writeState(c, filepath.Join(c.Runtime.State, "ticks", t.Key+".json"), b, false)
}
func (t *tick) advance(s config.Schedule, now time.Time) error {
	if s.Every != "" {
		d, e := time.ParseDuration(s.Every)
		if e != nil || d <= 0 {
			return errors.New("invalid interval")
		}
		t.Next = t.Next.Add((now.Sub(t.Next)/d + 1) * d)
		return nil
	}
	next, e := s.Next(now)
	if e != nil {
		return e
	}
	if t.Due.In(now.Location()).Format("200601021504") == next.Format("200601021504") {
		next, e = s.Next(next)
	}
	t.Next = next
	return e
}
func loadTick(c *config.Config, k string, s config.Schedule, now time.Time) (*tick, error) {
	revision := s.Cron + "|" + s.Every + "|" + c.Runtime.Timezone
	var t tick
	b, e := secret.File(filepath.Join(c.Runtime.State, "ticks", k+".json"), true)
	if e == nil {
		if json.Unmarshal(b, &t) != nil || t.Key != k {
			return nil, errors.New("bad scheduler journal")
		}
		if t.Revision == revision {
			return &t, nil
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	t = tick{Key: k, Revision: revision, Next: now}
	if s.Cron != "" {
		if e = t.advance(s, now); e != nil {
			return nil, e
		}
	}
	return &t, t.save(c)
}
func (a *App) Reload(ctx context.Context, next *config.Config) error {
	old := a.Config()
	if old.Runtime.State != next.Runtime.State || old.Runtime.Cache != next.Runtime.Cache || old.Limits.Concurrency != next.Limits.Concurrency || old.Limits.Bandwidth != next.Limits.Bandwidth || !reflect.DeepEqual(old.Metrics, next.Metrics) || old.Keychain != next.Keychain || !reflect.DeepEqual(old.Recovery, next.Recovery) {
		return errors.New("runtime paths, listener or trust settings require restart")
	}
	for name, v := range old.Stores {
		if w, ok := next.Stores[name]; ok && (w.Repository.Deduplication != v.Repository.Deduplication || w.S3.Bucket != v.S3.Bucket || w.S3.Prefix != v.S3.Prefix || w.S3.Profile != v.S3.Profile) {
			return errors.New("store migration required")
		}
	}
	fresh, e := Open(ctx, next, a.opts)
	if e != nil {
		return e
	}
	defer fresh.Close()
	if next.Recovery != nil {
		if _, e = fresh.ExportRecovery(ctx); e != nil {
			a.emit(event.Event{Kind: "recovery_failed"})
			return e
		}
	}
	a.mu.Lock()
	a.cfg = next
	a.mu.Unlock()
	return nil
}
func (a *App) Serve(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(a.life, cancel)
	defer stop()
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	c := a.Config()
	if e := reclaim(c); e != nil {
		return e
	}
	if e := Disk(c); e != nil {
		return e
	}
	unlock, e := Lock(c.Runtime.State, "scheduler", true)
	if e != nil {
		return e
	}
	defer unlock()
	if c.Metrics != nil {
		l, e := net.Listen("tcp", c.Metrics.Listen)
		if e != nil {
			return e
		}
		srv := http.Server{Handler: a.Metrics(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
		defer srv.Close()
		go srv.Serve(l)
	}
	for name := range c.Sources {
		if _, e := os.Stat(filepath.Join(c.Runtime.State, "cleanup-"+name+".json")); e == nil {
			timeout, done := context.WithTimeout(ctx, 2*time.Minute)
			e = a.Cleanup(timeout, name)
			done()
			if e != nil {
				a.emit(event.Event{Source: name, Kind: "cleanup_failed"})
			}
		}
	}
	if c.Recovery != nil {
		if _, e = a.ExportRecovery(ctx); e != nil {
			a.emit(event.Event{Kind: "recovery_failed"})
			return e
		}
	}
	running := map[string]bool{}
	ticks := map[string]*tick{}
	type result struct {
		k   string
		err error
	}
	results := make(chan result, c.Limits.Concurrency)
	var previous *config.Config
	var halt context.CancelFunc
	beat := time.NewTicker(time.Second)
	defer beat.Stop()
	for {
		c = a.Config()
		loc, _ := time.LoadLocation(c.Runtime.Timezone)
		now := time.Now().In(loc)
		if previous != c {
			if halt != nil {
				halt()
			}
			halt = a.startAdapters(ctx, c, &wg)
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
		var ready []*tick
		for k, s := range jobs {
			t := ticks[k]
			if t == nil || !running[k] && t.Revision != s.Cron+"|"+s.Every+"|"+c.Runtime.Timezone {
				t, e = loadTick(c, k, s, now)
				if e != nil {
					return e
				}
				ticks[k] = t
			}
			if name, ok := strings.CutPrefix(k, "run-"); ok {
				timeout, _ := time.ParseDuration(c.Sources[name].Limits.Timeout)
				due := t.Missed
				if due.IsZero() {
					due = t.Next
				}
				if !t.Alert && now.After(due.Add(timeout)) {
					a.emit(event.Event{Source: name, Kind: "expired"})
					t.Alert = true
					if e = t.save(c); e != nil {
						return e
					}
				}
			}
			if t.Next.After(now) {
				continue
			}
			if t.Due.IsZero() {
				t.Due = t.Next
				if e = t.save(c); e != nil {
					return e
				}
			}
			if !running[k] {
				ready = append(ready, t)
			}
		}
		sort.Slice(ready, func(i, j int) bool { return ready[i].Due.Before(ready[j].Due) })
		queued := len(ready)
		for _, t := range ready {
			if len(running) >= c.Limits.Concurrency {
				break
			}
			k, id := t.Key, t.id()
			running[k] = true
			queued--
			c := c
			wg.Go(func() {
				var err error
				if name, ok := strings.CutPrefix(k, "run-"); ok {
					_, err = a.run(ctx, name, id)
				} else {
					timeout, _ := time.ParseDuration(c.Limits.Timeout)
					bounded, done := context.WithTimeout(ctx, timeout)
					defer done()
					err = a.Verify(bounded, strings.TrimPrefix(k, "verify-"), false)
				}
				select {
				case results <- result{k, err}:
				case <-ctx.Done():
				}
			})
		}
		a.metrics.record("safe_runs_queued", float64(queued), false)
		select {
		case <-ctx.Done():
			return nil
		case <-beat.C:
		case res := <-results:
			delete(running, res.k)
			t := ticks[res.k]
			s, ok := jobs[res.k]
			if !ok {
				delete(ticks, res.k)
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			if res.err != nil {
				slog.Warn("scheduled operation failed", "job", res.k)
				if t.Missed.IsZero() {
					t.Missed = t.Due
				}
			} else {
				if t.Alert {
					a.emit(event.Event{Source: strings.TrimPrefix(res.k, "run-"), Kind: "recovered"})
					t.Alert = false
				}
				t.Missed = time.Time{}
			}
			if e = t.advance(s, time.Now().In(loc)); e != nil {
				return e
			}
			t.Due = time.Time{}
			if e = t.save(c); e != nil {
				return e
			}
		}
	}
}

func (a *App) startAdapters(ctx context.Context, c *config.Config, wg *sync.WaitGroup) context.CancelFunc {
	child, stop := context.WithCancel(ctx)
	for name := range c.Integrations {
		wg.Go(func() { a.deliver(child, name) })
	}
	return stop
}
