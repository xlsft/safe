package repository

import (
	"strings"
	"testing"
)

func TestDeleteFenceSurvivesRetry(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	add := func() error {
		w := r.Begin(ctx, "files", "server", "root", Nonce())
		return w.Add(Entry{Path: []byte("a"), Kind: "file", Size: 4}, strings.NewReader("data"))
	}
	must(t, add())
	key := r.blockPath("files", r.mac(r.scope("files"), []byte("data")))
	for _, op := range []string{"create", "get"} {
		r.Storage = brokenStore{m, op, deleting}
		failed(t, r.deleteBlock(ctx, key))
		must(t, m.Head(ctx, key))
		for k := range m {
			if strings.HasPrefix(k, deleting) {
				delete(m, k)
			}
		}
	}
	r.Storage = brokenStore{m, "list", deleting}
	failed(t, add())
	r.Storage = brokenStore{m, "delete", "/blocks/"}
	failed(t, r.deleteBlock(ctx, key))
	r.Storage = m
	must(t, r.deleteBlock(ctx, key))
	failed(t, m.Head(ctx, key))
	failed(t, add())
	count := 0
	for k := range m {
		if strings.HasPrefix(k, deleting) {
			count++
			delete(m, k)
		}
	}
	if count != 1 {
		t.Fatalf("want original fence after retry, got %d", count)
	}
	must(t, add())
}
