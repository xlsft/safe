package repository

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetireRefusesLastCopyPerSource(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	a := publish(t, r, capture(t, r, "web", "older"), "")
	b := publish(t, r, capture(t, r, "web", "current"), "")
	c := publish(t, r, capture(t, r, "files", "only"), "")
	all := []Snapshot{c, b, a}
	for _, expired := range [][]Snapshot{{a, c}, {a, b}, all} {
		_, err := r.Retire(ctx, all, expired)
		failed(t, err)
		for _, s := range all {
			if _, exists := m[r.record(s, "retired")]; exists {
				t.Fatalf("unsafe plan partially applied to %s", s.Source)
			}
		}
	}
}

type missingRetirementTime struct {
	memory
	undated string
}

func (m missingRetirementTime) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	return m.memory.Walk(ctx, prefix, func(k string, now time.Time) error {
		if k == m.undated {
			return fn(k, time.Time{})
		}
		return fn(k, now.Add(-25*time.Hour))
	})
}

func TestCollectRejectsMissingRetirementTimeBeforeAnyDelete(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	old := publish(t, r, capture(t, r, "web", "old"), "")
	undated := publish(t, r, capture(t, r, "web", "recent"), "")
	current := publish(t, r, capture(t, r, "web", "current"), "")
	all := []Snapshot{current, undated, old}
	live, err := r.Retire(ctx, all, all[1:])
	must(t, err)
	r.Storage = missingRetirementTime{m, r.record(undated, "retired")}
	failed(t, r.Collect(ctx, live, 24*time.Hour))
	must(t, r.CheckMany(ctx, all, 0, 1))
	for _, s := range all[1:] {
		if _, exists := m[r.record(s, "collected")]; exists {
			t.Fatal("recorded a collection despite the incomplete listing")
		}
	}
}

func TestCollectRejectsReplacedSurvivor(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	old := publish(t, r, capture(t, r, "web", "shared"), "")
	keep := publish(t, r, capture(t, r, "web", "shared"), "")
	_, err := r.Retire(ctx, []Snapshot{keep, old}, []Snapshot{old})
	must(t, err)
	live, err := r.Retire(ctx, []Snapshot{keep}, nil)
	must(t, err)
	if len(live) != 1 || live[0] != keep {
		t.Fatal("lost verified survivors on collection retry")
	}

	// An equal number of visible receipts does not imply the same survivors.
	delete(m, r.record(keep, "commits"))
	publish(t, r, capture(t, r, "web", "other"), "")
	if err = r.Collect(ctx, live, 0); !errors.Is(err, ErrInventoryChanged) {
		t.Fatalf("expected inventory mismatch, got %v", err)
	}
	must(t, r.Check(ctx, keep, 0, 1))
	if _, exists := m[r.record(old, "collected")]; exists {
		t.Fatal("recorded a collection after inventory changed")
	}
}
