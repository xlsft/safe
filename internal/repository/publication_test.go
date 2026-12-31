package repository

import (
	"errors"
	"testing"
)

func TestPublicationRejectsTruncatedBlock(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	base := publish(t, r, capture(t, r, "web", "first"), "")
	s := capture(t, r, "web", "second")
	key := r.blockPath("web", r.mac(r.scope("web"), []byte("second")))
	m[key] = m[key][:len(m[key])-1]
	for _, reason := range []string{"", "guard"} {
		if _, err := r.Commit(ctx, s, reason); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("accepted corrupt block with reason %q: %v", reason, err)
		}
	}
	latest, err := r.Resolve(ctx, "web", "latest", 0)
	must(t, err)
	holds, err := r.History(ctx, "web", true)
	must(t, err)
	if latest.ID != base.ID || len(holds) != 0 {
		t.Fatal("damaged candidate became visible")
	}
}

func TestOutcomeChecksTerminalMarkers(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	s := capture(t, r, "web", "data")
	check := func(want error) {
		t.Helper()
		got, err := r.Outcome(ctx, s.Source, s.Run)
		if !errors.Is(err, want) || (want == nil || want == ErrRejected) && (got.ID != s.ID || got.Reason != "guard") {
			t.Fatalf("got %v (%v) want %v", got, err, want)
		}
	}
	check(ErrMissing)
	s = publish(t, r, s, "guard")
	check(nil)
	must(t, r.Review(ctx, s.Source, s.ID, false))
	check(ErrRejected)
	for _, key := range []string{"holds", "rejected"} {
		r.Storage = brokenStore{m, "get", key}
		check(outage)
	}
	r.Storage = m
	delete(m, r.record(s, "rejected"))
	must(t, r.put(ctx, r.record(s, "rejected"), []byte("wrong")))
	check(ErrCorrupt)
	delete(m, r.record(s, "holds"))
	check(ErrCorrupt)
}

func TestApprovalRequiresReadableBaseline(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	base := publish(t, r, capture(t, r, "web", "first"), "")
	held := capture(t, r, "web", "second")
	held.Baseline = base.ID
	held = publish(t, r, held, "guard")
	for _, key := range []string{
		r.scope("web") + "manifests/" + base.ID,
		r.blockPath("web", r.mac(r.scope("web"), []byte("first"))),
	} {
		b := m[key]
		delete(m, key)
		err := r.Review(ctx, "web", held.ID, true)
		if !errors.Is(err, ErrMissing) {
			t.Fatalf("approval with missing baseline object %s: %v", key, err)
		}
		m[key] = b
		latest, err := r.Resolve(ctx, "web", "latest", 0)
		must(t, err)
		if latest.ID != base.ID {
			t.Fatal("approval changed latest")
		}
	}
	must(t, r.Review(ctx, "web", held.ID, true))
}
