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
