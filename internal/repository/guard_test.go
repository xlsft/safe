package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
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

func TestHardlinkAccountingAcrossBatches(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	w := r.Begin(ctx, "web", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "file", Path: []byte("item"), Size: 3}, strings.NewReader("abc")))
	for _, name := range []string{"a", "b"} {
		must(t, w.Add(Entry{Kind: "hardlink", Path: []byte(name), Link: []byte("item")}, nil))
	}
	for i := range 8191 {
		path := []byte(fmt.Sprintf("file-%d", i))
		must(t, w.Add(Entry{Kind: "file", Path: path}, nil))
		must(t, w.Add(Entry{Kind: "hardlink", Path: []byte(fmt.Sprintf("link-%d", i)), Link: path}, nil))
	}
	r.Storage = brokenStore{m, "get", "/blocks/"}
	s, err := w.Finish()
	must(t, err)
	if s.Bytes != 3 || s.LogicalBytes != 9 {
		t.Fatalf("unexpected byte counts: %+v", s)
	}
	r.Storage = m
	s.LogicalBytes = 0 // Older receipts have no per-path total.
	if s.LogicalSize() != 3 {
		t.Fatal("lost legacy size")
	}
	must(t, r.Check(ctx, s, 0, 1))
	s.LogicalBytes = math.MaxInt64 - 1
	w.links = map[[sha256.Size]byte]int64{sha256.Sum256([]byte("item")): 2}
	failed(t, w.countLinks(&s))
}

func TestHardlinkMissingTarget(t *testing.T) {
	r, _ := fresh(t)
	w := r.Begin(t.Context(), "web", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "hardlink", Path: []byte("link"), Link: []byte("missing")}, nil))
	_, err := w.Finish()
	failed(t, err)
}

type manifestCounter struct {
	memory
	reads map[string]int
}

func (m manifestCounter) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	m.reads[key]++
	return m.memory.Get(ctx, key, limit)
}

func TestHardlinkAccountingReadsEachManifestPageOnce(t *testing.T) {
	r, m := fresh(t)
	w := r.Begin(t.Context(), "web", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "file", Path: []byte("unlinked")}, nil))
	const targets = 2*8192 + 1
	// Put all targets before all aliases, as when two directory trees share files.
	for i := range targets {
		must(t, w.Add(Entry{Kind: "file", Path: []byte(fmt.Sprintf("a/%d", i))}, nil))
	}
	must(t, w.Add(Entry{Kind: "file", Path: []byte("a/data"), Size: 3}, strings.NewReader("abc")))
	for i := range targets {
		must(t, w.Add(Entry{Kind: "hardlink", Path: []byte(fmt.Sprintf("b/%d", i)), Link: []byte(fmt.Sprintf("a/%d", i))}, nil))
		if i%8192 == 0 {
			must(t, w.Add(Entry{Kind: "hardlink", Path: []byte(fmt.Sprintf("c/%d", i)), Link: []byte("a/data")}, nil))
		}
	}
	counter := manifestCounter{m, map[string]int{}}
	r.Storage = counter
	s, err := w.Finish()
	must(t, err)
	if s.Bytes != 3 || s.LogicalBytes != 12 {
		t.Fatalf("payload=%d logical=%d", s.Bytes, s.LogicalBytes)
	}
	pages, reads := 0, 0
	for key := range m {
		if strings.Contains(key, "/manifests/") {
			pages++
			reads += counter.reads[key]
		}
	}
	if pages < 3 || reads != pages {
		t.Fatalf("got %d reads for %d manifest objects, want one per object", reads, pages)
	}
	for key, count := range counter.reads {
		if !strings.Contains(key, "/manifests/") || count != 1 {
			t.Fatalf("unexpected reads of %q: %d", key, count)
		}
	}
}

func TestHardlinkAccountingRequiresReadableMetadataOnlyForLinks(t *testing.T) {
	r, m := fresh(t)
	r.Storage = brokenStore{m, "get", "/manifests/"}
	for _, withLink := range []bool{false, true} {
		w := r.Begin(t.Context(), "web", "server", "root", Nonce())
		must(t, w.Add(Entry{Kind: "file", Path: []byte("item")}, nil))
		if withLink {
			must(t, w.Add(Entry{Kind: "hardlink", Path: []byte("alias"), Link: []byte("item")}, nil))
		}
		_, err := w.Finish()
		if !withLink {
			must(t, err)
		} else if err != outage {
			t.Fatalf("expected manifest read failure, got %v", err)
		}
	}
}
