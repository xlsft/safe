package repository

import (
	"context"
	"errors"
	"testing"
	"time"
)

type incompleteRetirements struct {
	retirementTimes
	hidden string
}

func (m incompleteRetirements) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	return m.retirementTimes.Walk(ctx, prefix, func(k string, ts time.Time) error {
		if k == m.hidden {
			return nil
		}
		return fn(k, ts)
	})
}

func TestCollectRejectsUnlistedRetirement(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	old := publish(t, r, capture(t, r, "web", "shared", "old only"), "")
	young := publish(t, r, capture(t, r, "files", "shared"), "")
	web := publish(t, r, capture(t, r, "web", "current"), "")
	files := publish(t, r, capture(t, r, "files", "other"), "")
	all := []Snapshot{files, web, young, old}
	live, err := r.Retire(ctx, all, []Snapshot{old})
	must(t, err)
	live, err = r.Retire(ctx, live, []Snapshot{young})
	must(t, err)

	ages := retirementTimes{m, map[string]time.Duration{r.record(old, "retired"): 25 * time.Hour}}
	// HEAD sees the new retirement but LIST has no timestamp for it.
	r.Storage = incompleteRetirements{ages, r.record(young, "retired")}
	if err := r.Collect(ctx, live, 24*time.Hour); !errors.Is(err, ErrInventoryChanged) {
		t.Errorf("expected inventory mismatch, got %v", err)
	}
	must(t, r.CheckMany(ctx, all, 0, 1))
	if _, ok := m[r.record(old, "collected")]; ok {
		t.Fatal("checkpointed collection with incomplete retirement history")
	}

	r.Storage = ages
	must(t, r.Collect(ctx, live, 24*time.Hour))
	must(t, r.Check(ctx, young, 0, 1))
	failed(t, r.Check(ctx, old, 0, 1))
}
