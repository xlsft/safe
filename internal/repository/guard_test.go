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

func TestGuardDeletionExcludesOnlyServerRoot(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		kind, paths, remain, threshold, reason string
	}{
		{"server", "a", "b", "50%", "max_deletion"},
		{"server", "abc", "bc", "25%", "max_deletion"},
		{"server", "abcd", "bcd", "25%", ""},
		{"server", "", "a", "0%", ""},
		{"s3", ".abc", ".bc", "25%", ""},
		{"s3", ".abc", "abc", "0%", "max_deletion"},
	} {
		r, _ := fresh(t)
		snapshot := func(paths string) Snapshot {
			w := r.Begin(ctx, "web", tc.kind, "root", Nonce())
			kind := "object"
			if tc.kind == "server" {
				must(t, w.Add(Entry{Kind: "dir", Path: []byte(".")}, nil))
				kind = "file"
			}
			for _, p := range paths {
				must(t, w.Add(Entry{Kind: kind, Path: []byte(string(p))}, nil))
			}
			s, err := w.Finish()
			must(t, err)
			return s
		}
		publish(t, r, snapshot(tc.paths), "")
		var cfg config.Source
		cfg.Guard.MaxDeletion = tc.threshold
		why, err := r.Guard(ctx, snapshot(tc.remain), cfg)
		must(t, err)
		if why != tc.reason {
			t.Errorf("%+v: got %q", tc, why)
		}
	}
}
