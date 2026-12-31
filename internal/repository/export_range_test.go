package repository

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSkipUsesActualBlockLengths(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	w := r.Begin(ctx, "web", "server", "root", Nonce())
	// Shorter blocks than the root maximum exercise manifest lengths.
	w.root.BlockSize = 4
	w.buf = make([]byte, 3)
	must(t, w.Add(Entry{Path: []byte("item"), Kind: "file", Size: 8}, strings.NewReader("abcdefgh")))
	s, err := w.Finish()
	must(t, err)
	delete(m, r.blockPath("web", r.mac(r.scope("web"), []byte("def"))))
	must(t, r.Each(ctx, s, func(_ Entry, rd io.Reader) error {
		failed(t, Skip(rd, -1))
		failed(t, Skip(rd, 9))
		_, err := io.ReadFull(rd, make([]byte, 1))
		must(t, err)
		// Skip buffered "bc", unavailable "def" and the start of "gh".
		must(t, Skip(rd, 6))
		tail, err := io.ReadAll(rd)
		if string(tail) != "h" {
			t.Fatalf("unexpected tail %q", tail)
		}
		return err
	}))
	err = r.Each(ctx, s, func(_ Entry, rd io.Reader) error {
		return Skip(rd, 4)
	})
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("skipping into unavailable payload: %v", err)
	}
	failed(t, Skip(strings.NewReader("abc"), 4))
}
