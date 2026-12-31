package repository

import "testing"

func TestRetireRefusesLastCopyPerSource(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	a := publish(t, r, capture(t, r, "web", "older"), "")
	b := publish(t, r, capture(t, r, "web", "current"), "")
	c := publish(t, r, capture(t, r, "files", "only"), "")
	all := []Snapshot{c, b, a}
	for _, expired := range [][]Snapshot{{a, c}, {a, b}, all} {
		failed(t, r.Retire(ctx, all, expired))
		for _, s := range all {
			if _, exists := m[r.record(s, "retired")]; exists {
				t.Fatalf("unsafe plan partially applied to %s", s.Source)
			}
		}
	}
}
