package repository

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestResourceForkManifest(t *testing.T) {
	ctx := t.Context()
	r, _ := fresh(t)
	w := r.Begin(ctx, "tree", "server", "root", Nonce())
	must(t, w.Add(Entry{Path: []byte("."), Kind: "dir"}, nil))
	const attr = "com.apple.ResourceFork"
	// Base64 alone occupies 4 MiB, before wrapping it in the file metadata.
	want := bytes.Repeat([]byte{255, 1, 0}, 1<<20)
	v := Entry{Path: []byte("archive"), Kind: "file", Size: 4, Attrs: Attributes{attr: want}}
	must(t, w.Add(v, strings.NewReader("data")))
	snap, err := w.Finish()
	must(t, err)
	must(t, r.Check(ctx, snap, 0, 1))
	var found bool
	must(t, r.Each(ctx, snap, func(e Entry, rd io.Reader) error {
		if string(e.Path) == "archive" {
			b, err := io.ReadAll(rd)
			must(t, err)
			found = string(b) == "data" && bytes.Equal(e.Attrs[attr], want)
		}
		return nil
	}))
	if !found {
		t.Fatal("missing or altered resource fork or file data")
	}
}

func TestResourceForkManifestLimits(t *testing.T) {
	r, _ := fresh(t)
	w := r.Begin(t.Context(), "tree", "server", "root", Nonce())
	v := Entry{Kind: "file", Path: []byte("archive"), Version: "x"}
	raw, err := json.Marshal(v)
	must(t, err)
	v.Version += strings.Repeat("x", (7<<20)-len(raw))
	must(t, w.Add(v, nil))
	v.Version += "x"
	if err := w.Add(v, nil); err == nil || !strings.Contains(err.Error(), "archive") {
		t.Fatalf("expected size error naming file, got %v", err)
	}
	// A page still has a hard limit even if its size estimate is wrong.
	w.pending = append(w.pending, Item{Entry: &Entry{Version: strings.Repeat("x", 1<<20)}})
	failed(t, w.flush(""))
}
