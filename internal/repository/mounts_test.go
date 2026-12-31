package repository

import (
	"github.com/xlsft/safe/config"
	"testing"
)

func TestGuardDetectsMountLossAcrossSnapshots(t *testing.T) {
	r, m := fresh(t)
	ctx := t.Context()
	snap := func(names ...string) Snapshot {
		w := r.Begin(ctx, "web", "server", "root", Nonce())
		root := Entry{Kind: "dir", Path: []byte(".")}
		for _, p := range names {
			root.Mounts = append(root.Mounts, []byte(p))
		}
		must(t, w.Add(root, nil))
		must(t, w.Add(Entry{Kind: "dir", Path: []byte("vol")}, nil))
		s, e := w.Finish()
		must(t, e)
		return s
	}
	prev := publish(t, r, snap("/vol"), "")
	next := snap("/vol", "/new")
	reason, e := r.Guard(ctx, next, config.Source{})
	must(t, e)
	if reason != "" {
		t.Fatal(reason)
	}
	_, e = r.Guard(ctx, snap(), config.Source{})
	failed(t, e)
	r.Storage = brokenStore{m, "get", next.First}
	failed(t, r.requirePreviousMounts(ctx, prev, next))
	r.Storage = brokenStore{m, "get", prev.First}
	failed(t, r.requirePreviousMounts(ctx, prev, next))
}
