package engine

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/state"
)

func TestSchedulerLockUntilCleanupFinishes(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	delete(c.Sources, "files")
	c.Recovery = nil
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	hooks := &c.Sources["web"].Server.Hooks
	hooks.Before = []string{"/bin/sh", "-c", `: > "$1/started"; exec sleep 30`, "_", f.dir}
	hooks.After = []string{"/bin/sh", "-c", `
: > "$1/cleanup"
while [ -d "$1" ] && [ ! -f "$1/release" ]; do sleep 0.02; done
: > "$1/resumed"
`, "_", f.dir}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	defer func() {
		cancel()
		must(t, os.WriteFile(f.dir+"/release", nil, 0600))
		must(t, <-done)
		_, err := os.Stat(f.dir + "/resumed")
		must(t, err)
		release, err := state.Lock(c.Runtime.State, "scheduler", true)
		must(t, err)
		release()
	}()
	wait := func(marker string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(f.dir + "/" + marker); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("hook did not reach", marker)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait("started")
	cancel()
	wait("cleanup")

	other, err := Open(t.Context(), c, Options{AllowHooks: true, OnEvent: func(v event.Event) {
		if v.Kind == "cleanup_failed" {
			t.Error("second scheduler reported an active cleanup as failed")
		}
	}})
	must(t, err)
	defer other.Close()
	restart, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if err := other.Serve(restart); !errors.Is(err, state.ErrBusy) {
		t.Errorf("expected scheduler lock during cleanup, got %v", err)
	}
}
