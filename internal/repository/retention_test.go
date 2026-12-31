package repository

import (
	"context"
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

type interruptedDeletion struct {
	memory
	attempts int
}

func (m *interruptedDeletion) Delete(ctx context.Context, key string) error {
	m.attempts++
	if m.attempts == 2 {
		return outage
	}
	return m.memory.Delete(ctx, key)
}

func TestCollectRetriesOnlyUnfinishedDeletes(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	s := publish(t, r, capture(t, r, "web", "first", "second"), "")
	keep := publish(t, r, capture(t, r, "web", "current"), "")
	must(t, r.Retire(ctx, []Snapshot{keep, s}, []Snapshot{s}))
	storage := &interruptedDeletion{memory: m}
	r.Storage = storage
	failed(t, r.Collect(ctx, 0))
	must(t, r.Collect(ctx, 0))
	must(t, r.Collect(ctx, 0))
	if storage.attempts != 3 {
		t.Fatalf("expected two deletions and one retry, got %d requests", storage.attempts)
	}
}

func TestCollectionCheckpointAfterSuccess(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	s := publish(t, r, capture(t, r, "web", "contents"), "")
	keep := publish(t, r, capture(t, r, "web", "current"), "")
	must(t, r.Retire(ctx, []Snapshot{keep, s}, []Snapshot{s}))
	for _, fault := range []brokenStore{
		{m, "get", "/collected/"},
		{m, "get", "/manifests/" + s.ID},
		{m, "head", r.blockPath(s.Source, r.mac(r.scope(s.Source), []byte("contents")))},
		{m, "create", "/collected/"},
	} {
		r.Storage = fault
		failed(t, r.Collect(ctx, 0))
		if _, exists := m[r.record(s, "collected")]; exists {
			t.Fatal("marked an incomplete batch as collected")
		}
	}
	r.Storage = m
	must(t, r.Collect(ctx, 0))
	r.Storage = brokenStore{m, "get", "/manifests/" + s.ID}
	must(t, r.Collect(ctx, 0))
}

type retirementTimes struct {
	memory
	ages map[string]time.Duration
}

func (m retirementTimes) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	return m.memory.Walk(ctx, prefix, func(k string, now time.Time) error {
		return fn(k, now.Add(-m.ages[k]))
	})
}

func TestCollectRespectsMostRecentRetirement(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	first := publish(t, r, capture(t, r, "web", "shared", "old"), "")
	second := publish(t, r, capture(t, r, "files", "shared"), "")
	web := publish(t, r, capture(t, r, "web", "current"), "")
	files := publish(t, r, capture(t, r, "files", "other"), "")
	must(t, r.Retire(ctx, []Snapshot{files, web, second, first}, []Snapshot{first}))
	must(t, r.Retire(ctx, []Snapshot{files, web, second}, []Snapshot{second}))
	ages := map[string]time.Duration{r.record(first, "retired"): 25 * time.Hour}
	r.Storage = retirementTimes{m, ages}
	must(t, r.Collect(ctx, 24*time.Hour))
	must(t, r.Check(ctx, second, 0, 1))
	failed(t, r.Check(ctx, first, 0, 1))
	ages[r.record(second, "retired")] = 25 * time.Hour
	must(t, r.Collect(ctx, 24*time.Hour))
	failed(t, r.Check(ctx, second, 0, 1))
}
