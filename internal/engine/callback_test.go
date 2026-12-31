package engine

import (
	"context"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/state"
)

// With one slot, re-entering Verify from the completion callback used to
// wait forever. Failure callbacks must also see the released store lock.
func TestTerminalEventsReleaseWorkerAndStore(t *testing.T) {
	f := newArchive(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	var completed, failed bool
	f.opts.OnEvent = func(v event.Event) {
		switch v.Kind {
		case "completed":
			completed = true
			must(t, f.Verify(ctx, "archive", true))
		case "verify_failed":
			failed = true
			f.fault.Store(nil)
			must(t, f.Verify(ctx, "archive", true))
		}
	}
	_, e := f.Run(ctx, "web")
	must(t, e)
	f.deny("GET", "/blocks/")
	reject(t, f.Verify(ctx, "archive", true))
	if !completed || !failed {
		t.Fatal("missing terminal event")
	}
}

func TestCleanupEventDoesNotHoldRunLock(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	f.Config().Sources["web"].Server.Hooks.After = []string{"/usr/bin/false"}
	notified := false
	f.opts.OnEvent = func(v event.Event) {
		if v.Kind == "cleanup_failed" {
			notified = true
			if len(f.available) != 0 {
				t.Error("worker still acquired")
			}
			release, e := state.Lock(f.Config().Runtime.State, "run-web", true)
			must(t, e)
			release()
		}
	}
	_, e := f.Run(ctx, "web")
	reject(t, e)
	if !notified {
		t.Fatal("missing cleanup failure notification")
	}
}
