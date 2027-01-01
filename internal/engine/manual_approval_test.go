package engine

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/schedule"
)

func TestManualApprovalRecoversFailedSchedule(t *testing.T) {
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
	original, err := schedule.Load(c, "run-web", src.Schedule, time.Now().Add(-2*time.Minute))
	must(t, err)
	var events []string
	a, err := Open(t.Context(), c, Options{OnEvent: func(ev event.Event) {
		events = append(events, ev.Kind)
	}})
	must(t, err)
	defer a.Close()
	must(t, os.Rename(f.dir+"/tree", f.dir+"/offline"))
	serveFor(t, a, time.Second)
	must(t, os.Rename(f.dir+"/offline", f.dir+"/tree"))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	for _, approve := range []bool{false, true} {
		snap, err := f.Run(t.Context(), "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Review(t.Context(), "web", snap.ID, approve))
		serveFor(t, a, 300*time.Millisecond)
		tick, err := schedule.Load(c, "run-web", src.Schedule, time.Now())
		must(t, err)
		if tick.Alert == approve || tick.Missed.IsZero() != approve ||
			!tick.Next.Equal(original.Next.Add(time.Hour)) {
			t.Fatal(approve, tick, events)
		}
	}
	serveFor(t, a, 300*time.Millisecond)
	if strings.Join(events, ",") != "expired,failed,recovered" {
		t.Fatal(events)
	}
}

func TestManualApprovalCannotCoverLaterMiss(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	snap, err := f.Run(t.Context(), "web")
	if !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	missed := snap.Completed.Add(time.Nanosecond)
	must(t, f.Review(t.Context(), "web", snap.ID, true))
	tick := &schedule.Tick{Key: "run-web", Missed: missed, Next: missed.Add(time.Hour), Alert: true}
	if f.recoverManual(c, tick) || !tick.Alert {
		t.Fatal("old hold closed a newer incident", tick)
	}
}

func TestManualApprovalUsesHoldForCoverageAndApprovalForDeadline(t *testing.T) {
	c := senderSchedule(t, "1h")
	var events []string
	a, err := Open(t.Context(), c, Options{OnEvent: func(ev event.Event) {
		events = append(events, ev.Kind)
	}})
	must(t, err)
	defer a.Close()
	first := time.Now().Add(-90 * time.Minute)
	approval := time.Now()
	recordManualReceipt(c, "system", approval, first.Add(5*time.Second))
	tick := schedule.Tick{Key: "run-system", Next: first, Due: first}
	if !a.recoverManual(c, &tick) || !tick.AlertDue().Equal(first.Add(time.Hour)) ||
		strings.Join(events, ",") != "expired,recovered" || a.recoverManual(c, &tick) {
		t.Fatal(tick, events)
	}
	// Missed records the start of the incident even after another failed run.
	tick = schedule.Tick{Key: "run-system", Missed: first, Next: first.Add(2 * time.Hour), Alert: true}
	if a.recoverManual(c, &tick) || !tick.Alert {
		t.Fatal("approval masked a subsequent failed run", tick)
	}
	recordManualReceipt(c, "system", approval, approval.Add(time.Second))
	if a.recoverManual(c, &tick) {
		t.Fatal("accepted hold dated after its approval")
	}
}
