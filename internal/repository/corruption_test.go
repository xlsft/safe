package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestMalformedManifest(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	valid := capture(t, r, "s", "abcd")
	entry := Item{Entry: &Entry{Kind: "file", Path: []byte("f"), Size: 4}}
	ref := Item{Block: &Block{ID: r.mac(r.scope("s"), []byte("abcd")), Length: 4}}
	dir := r.scope("s") + "manifests/"
	modify := func(items []Item, next string) {
		raw, e := json.Marshal(page{items, next})
		must(t, e)
		delete(m, dir+valid.First)
		must(t, r.put(ctx, dir+valid.First, raw))
	}
	for _, tc := range []struct {
		name  string
		items []Item
		next  string
	}{
		{"empty", nil, ""}, {"trailing", []Item{entry, ref, entry}, ""},
		{"truncated", []Item{entry}, ""}, {"wrong-order", []Item{ref, entry}, ""},
		{"invalid-type", []Item{{}}, ""}, {"invalid-length", []Item{entry, {Block: &Block{ID: ref.Block.ID, Length: 5}}}, ""},
		{"bad-block", []Item{entry, {Block: &Block{ID: "bad", Length: 4}}}, ""},
		{"two-entries", []Item{entry, entry}, ""}, {"wrong-total", []Item{entry, ref, entry, ref}, ""},
		{"bad-link", []Item{entry, ref}, ".."}, {"cycle", []Item{entry, ref}, valid.First},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modify(tc.items, tc.next)
			failed(t, r.CheckMany(ctx, []Snapshot{valid}, 0, 1))
			failed(t, r.Each(ctx, valid, func(Entry, io.Reader) error { return nil }))
			failed(t, r.Each(ctx, valid, func(_ Entry, rd io.Reader) error { _, e := io.Copy(io.Discard, rd); return e }))
		})
	}
	modify([]Item{entry, ref}, "")
	other := valid
	other.Count++
	for _, s := range []Snapshot{{}, other, {ID: hash([]byte("missing")), Root: valid.Root}} {
		failed(t, r.Refs(ctx, s, func(string) error { return nil }))
		failed(t, r.Each(ctx, s, func(Entry, io.Reader) error { return nil }))
		_, e := r.Commit(ctx, s, "")
		failed(t, e)
	}
	badCtx, cancel := context.WithCancel(ctx)
	it, e := r.Iterator(badCtx, valid)
	must(t, e)
	cancel()
	_, e = it.Next()
	failed(t, e)
	delete(m, r.blockPath("s", ref.Block.ID))
	failed(t, r.Each(ctx, valid, func(_ Entry, rd io.Reader) error { _, e := io.ReadAll(rd); return e }))
	delete(m, dir+valid.First)
	must(t, r.put(ctx, dir+valid.First, []byte("invalid")))
	failed(t, r.Refs(ctx, valid, func(string) error { return nil }))
	must(t, r.Check(ctx, capture(t, r, "empty"), 0, 1))
}
func TestCaptureFailures(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	newWriter := func() *Writer { return r.Begin(ctx, "s", "server", "root", Nonce()) }
	canceled, stop := context.WithCancel(ctx)
	stop()
	failed(t, r.Begin(canceled, "s", "server", "root", Nonce()).Add(Entry{}, nil))
	failed(t, newWriter().Add(Entry{Size: 5}, strings.NewReader("short"[:3])))
	failed(t, newWriter().Add(Entry{Path: make([]byte, MaxEntryMetadata*3/4)}, nil))
	r.Storage = brokenStore{m, "head", "blocks"}
	failed(t, newWriter().Add(Entry{Size: 1}, strings.NewReader("x")))
	r.Storage = brokenStore{m, "create", "manifests"}
	w := newWriter()
	v := Entry{Path: bytes.Repeat([]byte("x"), 220000)}
	must(t, w.Add(v, nil))
	failed(t, w.Add(v, nil))
	_, e := w.Finish()
	failed(t, e)
	r.Storage = m
	w = newWriter()
	w.root.Started = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	_, e = w.Finish()
	failed(t, e)
	v2 := capture(t, r, "s", "file")
	v2.Completed = w.root.Started
	_, e = r.Commit(ctx, v2, "")
	failed(t, e)
}
