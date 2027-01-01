package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
	"github.com/xlsft/safe/internal/state"
)

func TestManualCommandNeedsCurrentApprovedReceipt(t *testing.T) {
	c := senderSchedule(t, "1h")
	ctx, _ := DeferCommandResult(t.Context())
	name := "system"
	q := offer(name, repo.Nonce(), c.Sources[name])
	snap := repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}
	var failure error
	a, err := Open(t.Context(), c, Options{
		Forward: func(context.Context, Offer, Capture) (repo.Snapshot, error) {
			return snap, failure
		},
	})
	must(t, err)
	defer a.Close()
	tick := &schedule.Tick{Key: "run-system", Next: snap.Completed.Add(-time.Minute), Alert: true}
	// Replaying an arbitrary occurrence is not a manual command.
	_, err = a.RunOccurrence(t.Context(), name, q.Run)
	must(t, err)
	other := q
	other.Target = "obsolete"
	must(t, ResolveCommand(ctx, a, other))
	failure = ErrHeld
	snap.Reason = "min_size"
	if err := ResolveCommand(ctx, a, q); !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	failure = nil
	snap.Reason = ""
	snap.Run = repo.Nonce()
	if err := ResolveCommand(ctx, a, q); !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	snap.Run = q.Run
	release, err := state.Lock(c.Runtime.State, "run-"+name, true)
	must(t, err)
	if err := ResolveCommand(ctx, a, q); !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	release()
	if a.recoverManual(c, tick) {
		t.Fatal("unrelated or unrecorded receipt recovered an alert")
	}
	// The watcher resolves pre-upgrade journals via ResolveOccurrence.
	_, err = a.ResolveOccurrence(ctx, name, q.Run)
	must(t, err)
	snap.Completed = snap.Completed.Add(-2 * time.Hour)
	must(t, ResolveCommand(ctx, a, q))
	if !a.recoverManual(c, tick) || tick.Alert {
		t.Fatal("older command displaced newer success", tick)
	}
}

func TestManualCommandAlertStateUnavailable(t *testing.T) {
	c := senderSchedule(t, "1h")
	name := "system"
	bad := manualPath(c, name)
	recordManual(c, name, time.Now())
	c.Runtime.State = bad // A regular file cannot hold the source lock.
	must(t, recordCommandProbe(c, offer(name, repo.Nonce(), c.Sources[name]), repo.Snapshot{Completed: time.Now()}, nil))
}
