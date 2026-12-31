package repository

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestResolveIDRequiresLivePublication(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	target := publish(t, r, capture(t, r, "web", "ok"), "")
	other := publish(t, r, capture(t, r, "files", "damaged"), "")
	m[r.record(other, "commits")] = []byte("truncated")
	held := publish(t, r, capture(t, r, "web", "hold"), "min_size")
	check := func(source, id string, want error) {
		t.Helper()
		got, err := r.ResolveID(ctx, source, id)
		if !errors.Is(err, want) || err == nil && got != target {
			t.Fatalf("resolve %s@%s: got %+v, %v, want %v", source, id, got, err, want)
		}
	}
	check("", target.ID, nil)
	check("web", target.ID, nil)
	check("web", target.Tag, ErrMissing)
	check("files", target.ID, ErrMissing)
	check("", other.ID, ErrCorrupt)
	check("", held.ID, ErrMissing)
	check("", hash(nil), ErrMissing)

	r.Storage = brokenStore{m, "head", "/retired/"}
	check("", target.ID, outage)
	r.Storage = m
	must(t, r.put(ctx, r.record(target, "retired"), []byte(target.ID)))
	check("web", target.ID, ErrMissing)

	// A receipt at the right key must still authenticate the exact root.
	receipt := r.record(target, "commits")
	for _, modified := range []Snapshot{other, {ID: target.ID, Root: other.Root}} {
		delete(m, receipt)
		raw, err := json.Marshal(modified)
		must(t, err)
		must(t, r.put(ctx, receipt, raw))
		check("", target.ID, ErrCorrupt)
	}
}

func TestResolveIDBySourcePartition(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	r.Config.Repository.Deduplication = "source"
	target := publish(t, r, capture(t, r, "peer.web", "ok"), "")
	other := publish(t, r, capture(t, r, "other", "damaged"), "")
	delete(m, r.record(other, "commits"))
	got, err := r.ResolveID(ctx, "", target.ID)
	must(t, err)
	if got != target {
		t.Fatal(got)
	}
	_, err = r.ResolveID(ctx, "", hash(nil))
	failed(t, err)
	r.Storage = brokenStore{m, "list", ""}
	_, err = r.ResolveID(ctx, "", target.ID)
	if !errors.Is(err, outage) {
		t.Fatal(err)
	}
	_, err = r.ResolveID(ctx, target.Source, target.ID)
	must(t, err) // source-qualified recovery needs no listing
	r.Storage = m
	otherKey := r.scope(other.Source) + "manifests/" + target.ID
	raw, err := json.Marshal(target.Root)
	must(t, err)
	must(t, r.put(ctx, otherKey, raw))
	_, err = r.ResolveID(ctx, "", target.ID)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatal("ambiguous ID", err)
	}
	delete(m, r.scope(target.Source)+"manifests/"+target.ID)
	_, err = r.ResolveID(ctx, "", target.ID)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatal("wrong partition", err)
	}
}
