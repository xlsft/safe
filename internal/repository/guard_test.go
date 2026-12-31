package repository

import (
	"testing"

	"github.com/xlsft/safe/config"
)

func TestGuardRootMetadata(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	w := r.Begin(ctx, "web", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "dir", Path: []byte(".")}, nil))
	s, err := w.Finish()
	must(t, err)
	why, err := r.Guard(ctx, s, config.Source{})
	must(t, err)
	if why != "empty" {
		t.Fatalf("first root-only snapshot: %q", why)
	}
	why, err = r.Guard(ctx, capture(t, r, "web", ""), config.Source{})
	must(t, err)
	if why != "" {
		t.Fatalf("zero-byte file: %q", why)
	}
	r.Storage = brokenStore{m, "get", s.First}
	_, err = r.Guard(ctx, s, config.Source{})
	failed(t, err)
}
