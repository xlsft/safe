package repository

import (
	"github.com/xlsft/safe/config"
	"strings"
	"testing"
	"time"
)

func TestRetain(t *testing.T) {
	var rows []Snapshot
	for i, name := range []string{"a", "b", "c", "d", "e"} {
		rows = append(rows, Snapshot{ID: name, Root: Root{Source: "x"}, Completed: time.Date(2026, 8, 31, 23-i, 0, 0, 0, time.UTC)})
	}
	old := rows[4]
	old.Completed = old.Completed.Add(-24 * time.Hour)
	old.ID = "f"
	rows = append(rows, old, Snapshot{Root: Root{Source: "retired"}})
	out := Expired(rows, map[string]config.Source{"x": {Tags: 2, Keep: map[string]int{"daily": 2}}}, time.UTC)
	if len(out) != 3 || out[0].ID != "c" || out[2].ID != "e" {
		t.Fatal(out)
	}
}

func TestPruneRechecksPayloadBeforeRetirementAndDeletion(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	older := publish(t, r, capture(t, r, "web", "first"), "")
	newer := publish(t, r, capture(t, r, "web", "second"), "")
	all, expired := []Snapshot{newer, older}, []Snapshot{older}
	must(t, r.CheckMany(ctx, all, 0, 1))
	var key string
	must(t, r.Refs(ctx, newer, func(k string) error {
		if strings.Contains(k, "/blocks/") {
			key = k
		}
		return nil
	}))
	// A same-length substitution still passes HEAD.
	m[key][0] ^= 1
	failed(t, r.Retire(ctx, all, expired))
	must(t, r.Check(ctx, older, 0, 1))
	if _, found := m[r.record(older, "retired")]; found {
		t.Fatal("retired the last readable snapshot")
	}
	m[key][0] ^= 1
	must(t, r.Retire(ctx, all, expired))
	m[key][0] ^= 1
	failed(t, r.Collect(ctx, 0))
	must(t, r.Check(ctx, older, 0, 1))
}
