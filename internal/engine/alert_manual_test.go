package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestManualBackupRecoversAfterRestart(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	src := c.Sources["web"]
	src.Limits.Timeout = "1m"
	c.Sources["web"] = src
	tick, err := schedule.Load(c, "run-web", src.Schedule, time.Now().Add(-2*time.Minute))
	must(t, err)
	var events []string
	record := func(ev event.Event) { events = append(events, ev.Kind) }
	f.opts.OnEvent = record
	must(t, os.Rename(f.dir+"/tree", f.dir+"/offline"))
	serveFor(t, f.App, 2*time.Second)
	must(t, f.Close())
	must(t, os.Rename(f.dir+"/offline", f.dir+"/tree"))
	if strings.Join(events, ",") != "expired,failed" {
		t.Fatal(events)
	}

	manual, err := Open(t.Context(), c, Options{OnEvent: record})
	must(t, err)
	snap, err := manual.Run(t.Context(), "web")
	must(t, err)
	must(t, manual.Close())
	if snap.Completed.IsZero() || snap.ID == "" {
		t.Fatal("missing approved receipt")
	}
	restarted, err := Open(t.Context(), c, Options{OnEvent: record})
	must(t, err)
	defer restarted.Close()
	serveFor(t, restarted, time.Second)
	serveFor(t, restarted, time.Second)
	saved, err := schedule.Load(c, "run-web", src.Schedule, time.Now())
	must(t, err)
	if saved.Alert || !saved.Missed.IsZero() || saved.LastAttempt != "" ||
		!saved.Next.Equal(tick.Next.Add(time.Hour)) || strings.Join(events, ",") != "expired,failed,completed,recovered" {
		t.Fatal(saved, events)
	}
}

func TestManualBackupRecoversLiveScheduler(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		var events []string
		a, err := Open(t.Context(), c, Options{
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
			Forward: func(context.Context, Offer, Capture) (repo.Snapshot, error) {
				return repo.Snapshot{}, ErrParentOffline
			},
		})
		must(t, err)
		defer a.Close()
		var failure error
		manual, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				return repo.Snapshot{Root: repo.Root{Run: q.Run}, Completed: time.Now()}, failure
			},
		})
		must(t, err)
		defer manual.Close()
		_, err = manual.Run(t.Context(), "system")
		must(t, err)
		time.Sleep(time.Second)
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- a.Serve(ctx) }()
		defer func() {
			stop()
			must(t, <-done)
		}()
		time.Sleep(65 * time.Second)
		for _, failure = range []error{ErrHeld, ErrUnconfirmed, ErrParentOffline} {
			if _, err := manual.Run(t.Context(), "system"); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			time.Sleep(3 * time.Second)
		}
		synctest.Wait()
		if strings.Join(events, ",") != "expired" {
			t.Fatal(events)
		}
		failure = nil
		_, err = manual.Run(t.Context(), "system")
		must(t, err)
		time.Sleep(35 * time.Second)
		synctest.Wait()
		if strings.Join(events, ",") != "expired,recovered" {
			t.Fatal(events)
		}
	})
}

func TestManualRecoveryRequiresMatchingCheckpoint(t *testing.T) {
	c := senderSchedule(t, "1h")
	now := time.Now()
	tick := &schedule.Tick{Key: "run-system", Alert: true, Next: now.Add(-2 * time.Minute)}
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	c.Limits.Disk.Max = "1B"
	recordManual(c, "system", now)
	if a.recoverManual(c, tick) {
		t.Fatal("accepted failed checkpoint")
	}
	c.Limits.Disk.Max = "1MiB"
	recordManual(c, "system", now.Add(time.Hour))
	if a.recoverManual(c, tick) {
		t.Fatal("accepted checkpoint from the future")
	}
	recordManual(c, "system", now)
	other := c.Clone()
	other.Node.Parent = "other"
	if a.recoverManual(other, tick) {
		t.Fatal("accepted success at another destination")
	}
	other.Node.Parent = c.Node.Parent
	src := other.Sources["system"]
	src.Schedule.Every = "0s"
	other.Sources["system"] = src
	if a.recoverManual(other, tick) {
		t.Fatal("discarded alert despite invalid interval")
	}
	if !a.recoverManual(c, tick) || tick.Alert {
		t.Fatal(tick)
	}
	if a.expire(c, tick, now) || !a.expire(c, tick, now.Add(time.Hour)) || a.recoverManual(c, tick) {
		t.Fatal("checkpoint applied to another interval", tick)
	}
	must(t, os.WriteFile(manualPath(c, "system"), []byte("bad"), 0600))
	if a.recoverManual(c, tick) {
		t.Fatal("accepted malformed checkpoint")
	}
}
