package repository

import (
	"errors"
	"testing"
)

func TestGCRetirementRequiresMatchingReceipt(t *testing.T) {
	ctx := t.Context()
	r, _ := fresh(t)
	old := publish(t, r, capture(t, r, "web", "old"), "")
	current := publish(t, r, capture(t, r, "web", "current"), "")
	must(t, r.put(ctx, r.record(old, "retired"), []byte(current.ID)))
	if _, err := r.History(ctx, "web", false); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("retirement with another snapshot ID: %v", err)
	}
}
