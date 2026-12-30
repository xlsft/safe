package repository

import (
	"github.com/xlsft/safe/config"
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
