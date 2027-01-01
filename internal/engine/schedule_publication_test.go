package engine

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/schedule"
)

// Queue a one-minute job long enough for the final readback to cross both
// the publication deadline and the next scheduled occurrence.
func slowPublication(t *testing.T) (*archive, time.Time) {
	t.Helper()
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	src := c.Sources["web"]
	src.Limits.Timeout, src.Schedule.Every = "1m", "1m"
	c.Sources["web"] = src

	due := time.Now().Add(-58 * time.Second)
	_, err := schedule.Load(c, "run-web", src.Schedule, due)
	must(t, err)
	deadline := due.Add(time.Minute)
	var read atomic.Bool
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/blocks/") {
			read.Store(true)
			time.Sleep(time.Until(deadline.Add(10 * time.Millisecond)))
		}
	})
	f.fault.Store(&h)
	t.Cleanup(func() {
		if !read.Load() {
			t.Error("no block readback")
		}
	})
	return f, deadline
}

func TestLatePublicationAfterReadback(t *testing.T) {
	f, deadline := slowPublication(t)
	var events []string
	f.opts.OnEvent = func(e event.Event) { events = append(events, e.Kind) }
	serveFor(t, f.App, 3*time.Second)
	rows, err := f.Snapshots(t.Context(), "archive", false)
	must(t, err)
	if len(rows) != 1 || !rows[0].Completed.After(deadline) {
		t.Errorf("expected one receipt after %v, got %v", deadline, rows)
	}
	if strings.Join(events, ",") != "completed,expired,recovered" {
		t.Fatalf("late publication events: %v", events)
	}
}

func TestRestartAfterSlowReadback(t *testing.T) {
	f, deadline := slowPublication(t)
	c := f.Config()
	src := c.Sources["web"]
	marker := f.dir + "/hooks"
	src.Server.Hooks.Before = []string{"/bin/sh", "-c", `echo begin >> "$1"`, "_", marker}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f.opts.OnEvent = func(e event.Event) {
		if e.Kind == "completed" {
			cancel() // Stop before the scheduler saves the completed occurrence.
		}
	}
	must(t, f.Serve(ctx))
	must(t, f.Close())
	tick, err := schedule.Load(c, "run-web", src.Schedule, time.Now())
	must(t, err)
	if tick.Due.IsZero() {
		t.Fatal("expected an in-flight occurrence on disk")
	}

	restarted, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer restarted.Close()
	serveFor(t, restarted, time.Second)
	rows, err := restarted.Snapshots(t.Context(), "archive", false)
	must(t, err)
	hooks, err := os.ReadFile(marker)
	must(t, err)
	if len(rows) != 1 || rows[0].Run != tick.ID() || string(hooks) != "begin\n" {
		t.Fatalf("got %d receipts, before hooks %q", len(rows), hooks)
	}
	saved, err := schedule.Load(c, "run-web", src.Schedule, time.Now())
	must(t, err)
	if !saved.Due.IsZero() || !saved.Next.Equal(deadline.Add(time.Minute)) {
		t.Fatalf("unexpected schedule after restart: %+v", saved)
	}
}
