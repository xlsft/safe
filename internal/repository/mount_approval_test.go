package repository

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func mountCandidate(t *testing.T, r *Repo, selection string, volume, mounted bool) Snapshot {
	t.Helper()
	w := r.Begin(t.Context(), "web", "server", selection, Nonce())
	root := Entry{Kind: "dir", Path: []byte(".")}
	if mounted {
		root.Mounts = [][]byte{[]byte("/vol")}
	}
	must(t, w.Add(root, nil))
	if volume {
		must(t, w.Add(Entry{Kind: "dir", Path: []byte("vol")}, nil))
	}
	if mounted {
		must(t, w.Add(Entry{Kind: "file", Path: []byte("vol/item"), Size: 3}, strings.NewReader("old")))
	}
	s, err := w.Finish()
	must(t, err)
	return s
}

func TestLostMountBlocksHoldAndApproval(t *testing.T) {
	var cfg config.Source
	cfg.Guard.MinSize = "2B"
	for _, mode := range []string{"empty", "min_size"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r, _ := fresh(t)
			base := publish(t, r, mountCandidate(t, r, "root", true, true), "")
			s := mountCandidate(t, r, "root", mode == "min_size", false)
			s.Baseline = base.ID
			reason, err := r.Guard(ctx, s, cfg)
			if err == nil || !strings.Contains(err.Error(), "previously captured mount") || reason != "" {
				t.Errorf("guard returned %q, %v", reason, err)
			}

			// Simulate a candidate held by a previous version.
			held := publish(t, r, s, mode)
			err = r.Review(ctx, "web", held.ID, true)
			if err == nil || !strings.Contains(err.Error(), "previously captured mount") {
				t.Fatalf("approval returned %v", err)
			}
			must(t, r.Review(ctx, "web", held.ID, false))
			latest, err := r.Resolve(ctx, "web", "latest", 0)
			must(t, err)
			if latest.ID != base.ID {
				t.Fatal("lost volume changed latest")
			}
		})
	}
}

func TestPlannedMountRemoval(t *testing.T) {
	ctx := t.Context()
	r, _ := fresh(t)
	base := publish(t, r, mountCandidate(t, r, "root", true, true), "")
	next := mountCandidate(t, r, "new selection", true, false)
	next.Baseline = base.ID
	reason, err := r.Guard(ctx, next, config.Source{})
	must(t, err)
	if reason != "selection_changed" {
		t.Fatalf("unexpected hold reason %q", reason)
	}
	held := publish(t, r, next, reason)
	must(t, r.Review(ctx, "web", held.ID, true))
}

func TestLostMountWithoutRootEntry(t *testing.T) {
	ctx := t.Context()
	r, _ := fresh(t)
	publish(t, r, mountCandidate(t, r, "root", true, true), "")
	w := r.Begin(ctx, "web", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "dir", Path: []byte("vol"), Mounts: [][]byte{[]byte("/vol")}}, nil))
	nonRoot, err := w.Finish()
	must(t, err)
	for _, s := range []Snapshot{capture(t, r, "web"), nonRoot} {
		reason, err := r.Guard(ctx, s, config.Source{})
		if err == nil || !strings.Contains(err.Error(), "previously captured mount") || reason != "" {
			t.Fatalf("manifest without root returned %q, %v", reason, err)
		}
	}
}

func TestRequiredMountsUseHeldTree(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	s := mountCandidate(t, r, "root", true, true)
	must(t, r.RequireMounts(ctx, s, []string{"/vol"}))
	failed(t, r.RequireMounts(ctx, s, []string{"/vol", "/other"}))
	r.Storage = brokenStore{m, "get", s.First}
	if err := r.RequireMounts(ctx, s, []string{"/vol"}); err != outage {
		t.Fatalf("expected manifest error, got %v", err)
	}
}
