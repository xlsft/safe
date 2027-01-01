package repository

import (
	"errors"
	"testing"
)

func TestHistoryAuthenticatesRejection(t *testing.T) {
	ctx := t.Context()
	r, _ := fresh(t)
	held := publish(t, r, capture(t, r, "web", "one"), "guard")
	must(t, r.put(ctx, r.record(held, "rejected"), []byte("another ID")))
	if _, err := r.History(ctx, "web", true); !errors.Is(err, ErrCorrupt) {
		t.Error("unrelated rejection suppressed a pending review", err)
	}
}
