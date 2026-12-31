package repository

import (
	"bytes"
	"io"
	"testing"
)

func TestReplayLargeManifestParts(t *testing.T) {
	r, _ := fresh(t)
	ctx := t.Context()
	r.Config.Repository.Block = "8MiB"
	w := r.Begin(ctx, "demo", "s3", "demo", Nonce())
	w.SetPrefix("app/")
	const total int64 = 83886080001
	entry := Entry{Kind: "object", Path: []byte("app/large"), Size: total}
	must(t, w.add(Item{Entry: &entry}))
	w.root.Count = 1
	w.root.Bytes = total
	data := bytes.Repeat([]byte("abcd"), 1<<21)
	block, _, e := r.putBlock(ctx, "demo", data)
	must(t, e)
	for range 10000 {
		must(t, w.add(Item{Block: &block}))
	}
	tail, _, e := r.putBlock(ctx, "demo", []byte("!"))
	must(t, e)
	must(t, w.add(Item{Block: &tail}))
	s, e := w.Finish()
	must(t, e)
	s, e = r.Commit(ctx, s, "")
	must(t, e)
	s, e = r.Resolve(ctx, "demo", "latest", 10)
	must(t, e)
	must(t, r.CheckMany(ctx, []Snapshot{s}, 0, 1))
	must(t, r.Each(ctx, s, func(v Entry, rd io.Reader) error {
		parts := rd.(*reader)
		_, err := parts.NextPart(total + 1)
		failed(t, err)
		// Skip across manifest pages without reading the entire payload.
		_, err = parts.NextPart(total - (5 << 30) - 3)
		must(t, err)
		big, err := parts.NextPart(5 << 30)
		must(t, err)
		end, err := parts.NextPart(3)
		must(t, err)
		for range 2 {
			_, err = big.Seek(-6, io.SeekEnd)
			must(t, err)
			got, err := io.ReadAll(big)
			must(t, err)
			if string(got) != "abcdab" {
				t.Fatalf("part end %q", got)
			}
			_, err = end.Seek(0, io.SeekStart)
			must(t, err)
			got, err = io.ReadAll(end)
			must(t, err)
			if string(got) != "cd!" {
				t.Fatalf("tail %q", got)
			}
		}
		return nil
	}))
}

func TestReplayPartErrors(t *testing.T) {
	r, m := fresh(t)
	ctx := t.Context()
	s := capture(t, r, "demo", "abcd")
	must(t, r.Each(ctx, s, func(v Entry, rd io.Reader) error {
		p := rd.(*reader)
		bad := p.clone()
		bad.left = 1 // the block is longer than the declared entry
		_, e := bad.NextPart(1)
		failed(t, e)
		part, e := p.NextPart(v.Size)
		must(t, e)
		r.Storage = brokenStore{m, "get", ""}
		_, e = part.Seek(1, io.SeekStart)
		must(t, e)
		_, e = io.ReadAll(part)
		failed(t, e)
		r.Storage = m
		_, e = part.Seek(0, io.SeekStart)
		must(t, e)
		data, e := io.ReadAll(part)
		must(t, e)
		if string(data) != "abcd" {
			t.Fatalf("retry returned %q", data)
		}
		return nil
	}))
}
