package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
	"github.com/xlsft/safe/internal/state"
)

func TestServeMissedJobsAndReload(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	address := listener.Addr().String()
	must(t, listener.Close())
	withMetrics := func(plan string) string {
		return plan + "metrics: {listen: '" + address + "'}\n"
	}
	*c = *f.plan(t, func(plan string) string {
		return withMetrics(strings.Replace(plan, "prefix: files/", "prefix: files/, credentials: {file: "+f.dir+"/missing}", 1))
	})
	past := time.Now().UTC().Add(-5 * time.Hour)
	_, e = schedule.Load(c, "run-web", c.Sources["web"].Schedule, past)
	must(t, e)
	// Recover a durable cleanup journal before running the first occurrence.
	must(t, os.WriteFile(c.Runtime.State+"/cleanup-web.json", []byte("bad"), 0600))
	events := make(chan event.Event, 16)
	f.opts.OnEvent = func(v event.Event) {
		if v.Kind == "cleanup_failed" {
			if err := os.Remove(c.Runtime.State + "/cleanup-web.json"); err != nil {
				t.Error(err)
			}
		}
		events <- v
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	defer func() { cancel(); must(t, <-done) }()
	want := map[string]bool{"cleanup_failed": true, "expired": true, "recovered": true, "failed": true, "completed": true}
	for len(want) > 0 {
		select {
		case v := <-events:
			if v.Kind == "completed" && v.Source != "web" || v.Kind == "failed" && v.Source != "files" {
				t.Fatal(v)
			}
			delete(want, v.Kind)
		case <-ctx.Done():
			t.Fatalf("missing events %v", want)
		}
	}
	for !strings.Contains(metricsText(f.App), "safe_verify_last_success_timestamp_seconds") {
		select {
		case <-ctx.Done():
			t.Fatal("verification not scheduled")
		case <-time.After(10 * time.Millisecond):
		}
	}
	next := f.plan(t, func(plan string) string {
		web, _, _ := strings.Cut(plan, "  files:")
		return withMetrics(strings.Replace(web, "    schedule: {every: 1h}", "    schedule: {every: 2h}", 1))
	})
	must(t, f.Reload(ctx, next))
	select {
	case v := <-events:
		if v.Kind != "completed" || v.Source != "web" {
			t.Fatal(v)
		}
	case <-ctx.Done():
		t.Fatal("revised schedule did not run")
	}
}

func TestServeStartupFailures(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	blocked := *c
	blocked.Runtime.Timezone = "invalid zone"
	reject(t, f.Reload(ctx, &blocked))
	blocked = *c
	st := c.Stores["archive"]
	st.S3.Prefix = "changed/"
	blocked.Stores = map[string]config.Store{"archive": st}
	reject(t, f.Reload(ctx, &blocked))
	f.deny("GET", "store.json")
	next := *c
	reject(t, f.Reload(ctx, &next))
	if f.Config() != c {
		t.Fatal("failed reload activated")
	}
	reject(t, f.Serve(ctx))
	f.fault.Store(nil)
	c.Recovery = nil
	release, e := state.Lock(c.Runtime.State, "scheduler", true)
	must(t, e)
	reject(t, f.Serve(ctx))
	release()
	c.Metrics = &struct{ Listen string }{"127.0.0.1:99999"}
	reject(t, f.Serve(ctx))
	c.Metrics = nil
	must(t, os.MkdirAll(c.Runtime.State+"/ticks", 0700))
	must(t, os.WriteFile(c.Runtime.State+"/ticks/run-web.json", []byte("bad"), 0600))
	reject(t, f.Serve(ctx))
	c.Runtime.Cache = f.dir + "/key"
	reject(t, f.Serve(ctx))
	c.Runtime.State = f.dir + "/["
	reject(t, f.Serve(ctx))
}

func TestInterruptedHooks(t *testing.T) {
	f := newArchive(t)
	c, ctx := f.Config(), t.Context()
	s := c.Sources["web"]
	s.Server.Hooks.After = []string{"/usr/bin/false"}
	s.Server.Hooks.Before = []string{"/usr/bin/false"}
	sink := func(repository.Entry, io.Reader) error { return nil }
	capture := func() error { return f.capture(ctx, c, "web", s, sink) }
	if e := capture(); e == nil || !strings.Contains(e.Error(), "before:") || !strings.Contains(e.Error(), "cleanup:") {
		t.Fatal(e)
	}
	reject(t, capture())
	reject(t, f.Cleanup(ctx, "web"))
	s.Server.Hooks.After = []string{"/usr/bin/true"}
	reject(t, f.Cleanup(ctx, "web"))
	path := c.Runtime.State + "/cleanup-web.json"
	data, e := json.Marshal(s.Server)
	must(t, e)
	must(t, os.WriteFile(path, data, 0600))
	must(t, os.Chmod(path, 0644))
	reject(t, f.Cleanup(ctx, "web"))
	must(t, os.Chmod(path, 0600))
	must(t, f.Cleanup(ctx, "web"))
	must(t, f.Cleanup(ctx, "web"))
	c.Limits.Disk.Max = "1B"
	reject(t, capture())
	s.Server.Root = c.Runtime.State
	reject(t, capture())
	s.Server.Root = f.dir + "/absent"
	_, e = f.Plan(ctx, "web")
	reject(t, e)
}

func TestAdmissionAndLocks(t *testing.T) {
	f := newArchive(t)
	c, ctx := f.Config(), t.Context()
	_, e := f.Run(ctx, "missing")
	reject(t, e)
	_, e = f.Plan(ctx, "missing")
	reject(t, e)
	reject(t, f.Review(ctx, "missing", "id", true))
	reject(t, f.Verify(ctx, "missing", false))
	_, e = f.Prune(ctx, "missing", config.Secret{}, true)
	reject(t, e)
	release, e := state.Lock(c.Runtime.State, "store-archive", true)
	must(t, e)
	_, e = f.Run(ctx, "web")
	reject(t, e)
	reject(t, f.Review(ctx, "web", "id", true))
	reject(t, f.Restore(ctx, "archive", "web@latest", t.TempDir()))
	_, e = f.Export(ctx, "web@latest", "")
	reject(t, e)
	reject(t, f.Verify(ctx, "archive", false))
	_, e = f.Prune(ctx, "archive", config.Secret{}, false)
	reject(t, e)
	release()
	release, e = state.Lock(c.Runtime.State, "run-web", true)
	must(t, e)
	_, e = f.Run(ctx, "web")
	reject(t, e)
	reject(t, f.Cleanup(ctx, "web"))
	release()
	c.Runtime.Cache = f.dir + "/key"
	_, e = f.Run(ctx, "web")
	reject(t, e)
	f.available <- struct{}{}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, parent := range []context.Context{cancelled, ctx} {
		if parent == ctx {
			f.Close()
		}
		if _, e = f.Run(parent, "web"); !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	}
}

func TestScheduledStoreCompatibility(t *testing.T) {
	c := &config.Config{Sources: map[string]config.Source{
		"web": {To: "archive"}, "files": {To: "archive"}, "db": {To: "other"},
	}}
	for _, tc := range []struct {
		active, next string
		conflict     bool
	}{
		{"run-web", "verify-archive", true},
		{"verify-archive", "run-web", true},
		{"run-web", "run-files", false},
		{"verify-archive", "run-db", false},
		{"run-web", "verify-other", false},
	} {
		running := map[string]storeUse{tc.active: scheduledStore(c, tc.active)}
		if scheduledStore(c, tc.next).conflicts(running) != tc.conflict {
			t.Errorf("%s active, %s next: want conflict=%v", tc.active, tc.next, tc.conflict)
		}
	}
}

func TestServeCoincidentBackupAndVerification(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	c.Limits.Concurrency = 2
	f.available = make(chan struct{}, 2)
	delete(c.Sources, "files")
	src := c.Sources["web"]
	log := f.dir + "/hooks"
	src.Server.Hooks.Before = []string{"/bin/sh", "-c", `echo started >> "$1"`, "_", log}
	src.Server.Hooks.After = []string{"/usr/bin/true"}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	defer func() { cancel(); must(t, <-done) }()
	for {
		text := metricsText(f.App)
		if strings.Contains(text, `result="failed"`) {
			t.Fatal(text)
		}
		if strings.Contains(text, "safe_verify_last_success_timestamp_seconds") && strings.Contains(text, `result="completed"`) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(text)
		case <-time.After(10 * time.Millisecond):
		}
	}
	b, err := os.ReadFile(log)
	must(t, err)
	if string(b) != "started\n" {
		t.Fatalf("unexpected hook count: %q", b)
	}
}

func TestServeBusyLockKeepsOccurrence(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	unlock, err := state.Lock(c.Runtime.State, "store-archive", true)
	must(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	defer func() { cancel(); must(t, <-done) }()
	waitFor := func(metric string) {
		t.Helper()
		for {
			text := metricsText(f.App)
			if strings.Contains(text, `result="failed"`) {
				t.Fatal(text)
			}
			if strings.Contains(text, metric) {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(metric, text)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor("safe_runs_queued 2")
	var id string
	for key, rule := range map[string]config.Schedule{"run-web": c.Sources["web"].Schedule, "verify-archive": c.Stores["archive"].Verify.Schedule} {
		tick, err := schedule.Load(c, key, rule, time.Now())
		must(t, err)
		if tick.Due.IsZero() || !tick.Next.Equal(tick.Due) || !tick.Missed.IsZero() {
			t.Fatal(tick)
		}
		if key == "run-web" {
			id = tick.ID()
		}
	}
	unlock()
	waitFor("safe_verify_last_success_timestamp_seconds")
	waitFor(`result="completed"`)
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	rows, err := r.History(ctx, "web", false)
	must(t, err)
	if len(rows) != 1 || rows[0].Run != id {
		t.Fatalf("expected one receipt for %s, got %v", id, rows)
	}
}

func TestVerifySharesWorkerLimit(t *testing.T) {
	f := newArchive(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		http.Error(w, "denied", http.StatusForbidden)
	})
	f.fault.Store(&h)
	done := make(chan error, 1)
	go func() { done <- f.Verify(ctx, "archive", true) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("verification never entered repository")
	}
	if text := metricsText(f.App); !strings.Contains(text, "safe_runs_active 1") {
		t.Error(text)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := f.Run(stopped, "web"); !errors.Is(err, context.Canceled) {
		t.Errorf("backup while verifying: %v", err)
	}
	close(release)
	reject(t, <-done)
	if len(f.available) != 0 {
		t.Fatal("verification leaked a worker after failure")
	}
	f.available <- struct{}{}
	if err := f.Verify(stopped, "archive", true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-f.available
}

func TestVerificationTimeoutStartsAfterAdmission(t *testing.T) {
	f := newArchive(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f.available <- struct{}{}
	unlock, err := state.Lock(f.Config().Runtime.State, "store-archive", false)
	must(t, err)
	defer unlock()
	done := make(chan error, 1)
	go func() { done <- f.verify(ctx, "archive", false, 10*time.Millisecond) }()
	select {
	case err := <-done:
		t.Fatalf("verification finished while waiting for a worker: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	<-f.available
	if err := <-done; !errors.Is(err, state.ErrBusy) {
		t.Fatalf("expected store admission after worker release: %v", err)
	}
}

func TestServeLogsFailedStartupCleanupWithoutIntegrations(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	delete(c.Sources, "uploads")
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	web := c.Sources["web"]
	web.Server = &config.Server{Local: true, Root: t.TempDir()}
	web.Server.Hooks.After = []string{"/usr/bin/false", "private-hook-argument"}
	c.Sources["web"] = web
	data, err := json.Marshal(web.Server)
	must(t, err)
	journal := c.Runtime.State + "/cleanup-web.json"
	must(t, os.WriteFile(journal, data, 0600))

	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, err := Open(ctx, c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- ServeWithReady(ctx, a, ready) }()
	select {
	case <-ready:
		cancel()
		must(t, <-done)
	case err := <-done:
		t.Fatalf("scheduler exited before startup cleanup: %v", err)
	}
	var record struct{ Level, Msg, Source, Retry string }
	must(t, json.Unmarshal(log.Bytes(), &record))
	if record.Level != "ERROR" || record.Msg != "cleanup_failed" || record.Source != "web" || record.Retry != "safe cleanup web --allow-hooks" || strings.Contains(log.String(), "private-hook-argument") {
		t.Fatalf("unexpected cleanup log: %s", log.String())
	}
	got, err := os.ReadFile(journal)
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("pending cleanup changed")
	}
}
