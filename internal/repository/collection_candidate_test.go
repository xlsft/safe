package repository

import (
	"errors"
	"testing"
)

func TestCollectRetriesAfterFalseMissingHead(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	old := publish(t, r, capture(t, r, "web", "old"), "")
	current := publish(t, r, capture(t, r, "web", "current"), "")
	live, err := r.Retire(ctx, []Snapshot{current, old}, []Snapshot{old})
	must(t, err)
	key := r.blockPath(old.Source, r.mac(r.scope(old.Source), []byte("old")))
	done := r.record(old, "collected")

	// LIST and GET see the block, but HEAD returns a transient 404.
	r.Storage = brokenStore{m, "stale", key}
	failed(t, r.Collect(ctx, live, 0))
	must(t, m.Head(ctx, key))
	if _, ok := m[done]; ok {
		t.Fatal("marked a skipped block as collected")
	}
	r.Storage = m
	must(t, r.Collect(ctx, live, 0))
	if !errors.Is(m.Head(ctx, key), ErrMissing) {
		t.Fatal("retry left the retired block in storage")
	}
	must(t, m.Head(ctx, done))
	must(t, r.Check(ctx, current, 0, 1))
}

func TestCollectConfirmsInterruptedDeleteBeforeCheckpoint(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	old := publish(t, r, capture(t, r, "web", "old"), "")
	current := publish(t, r, capture(t, r, "web", "current"), "")
	live, err := r.Retire(ctx, []Snapshot{current, old}, []Snapshot{old})
	must(t, err)
	key := r.blockPath(old.Source, r.mac(r.scope(old.Source), []byte("old")))
	done := r.record(old, "collected")
	must(t, m.Delete(ctx, key))

	r.Storage = brokenStore{m, "get", key}
	if err := r.Collect(ctx, live, 0); !errors.Is(err, outage) {
		t.Fatalf("unconfirmed deletion: %v", err)
	}
	if _, ok := m[done]; ok {
		t.Fatal("marked an unconfirmed deletion as collected")
	}
	r.Storage = brokenStore{m, "delete", key}
	must(t, r.Collect(ctx, live, 0))
	must(t, m.Head(ctx, done))
}
