package engine

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestScheduleReconcileOriginalStore(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	c := f.Config()
	rule := c.Sources["web"].Schedule
	tick, err := schedule.Load(c, "run-web", rule, time.Now().Add(-5*time.Second))
	must(t, err)
	tick.Due = tick.Next
	must(t, tick.Save(c))
	_, err = f.RunOccurrence(ctx, "web", tick.ID())
	must(t, err)
	// The commit succeeded, but its final response never reached the scheduler.
	tick.Unconfirmed = true
	must(t, tick.Save(c))

	next := f.extraStore(t, "backup/")
	c.Recovery, next.Recovery = nil, nil
	creator, err := Open(ctx, next, Options{})
	must(t, err)
	must(t, creator.Init(ctx, "extra"))
	must(t, creator.Close())
	s := next.Sources["web"]
	s.To = "extra"
	next.Sources["web"] = s
	delete(next.Sources, "files")
	for name, st := range next.Stores {
		st.Verify = nil
		next.Stores[name] = st
	}
	must(t, f.Reload(ctx, next))
	var events []event.Event
	f.opts.OnEvent = func(ev event.Event) { events = append(events, ev) }
	serveFor(t, f.App, 2*time.Second)
	result, err := schedule.Load(next, "run-web", rule, time.Now())
	must(t, err)
	if result.Unconfirmed || !result.Missed.IsZero() || len(events) != 1 ||
		events[0].Kind != "completed" || events[0].Store != "archive" || events[0].Run != tick.ID() {
		t.Fatal(result, events)
	}
}

func TestSchedulePendingRouteAcrossRestart(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		var offers []Offer
		options := Options{Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
			offers = append(offers, q)
			return repo.Snapshot{}, ErrUnconfirmed
		}}
		a, err := Open(t.Context(), c, options)
		must(t, err)
		serveFor(t, a, time.Second)
		must(t, a.Close())
		if len(offers) != 2 || !offers[1].Probe {
			t.Fatal(offers)
		}
		// The same target name on a different parent is not the same route.
		next := c.Clone()
		next.Node.Parent = "another"
		s := next.Sources["system"]
		s.Parent, s.Schedule.Every = "elsewhere", "2h"
		next.Sources["system"] = s
		a, err = Open(t.Context(), next, options)
		must(t, err)
		serveFor(t, a, 6*time.Second)
		must(t, a.Close())
		if len(offers) != 2 {
			t.Fatal("contacted a different parent", offers)
		}
		next.Node.Parent = c.Node.Parent
		a, err = Open(t.Context(), next, options)
		must(t, err)
		defer a.Close()
		serveFor(t, a, 6*time.Second)
		if len(offers) != 4 || !offers[2].Probe || offers[2].Run != offers[0].Run ||
			offers[2].Target != offers[0].Target || !offers[3].Probe {
			t.Fatal(offers)
		}
	})
}
