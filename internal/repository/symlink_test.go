package repository

import (
	"errors"
	"os"
	"testing"
)

func TestCountSymlinkHardlinks(t *testing.T) {
	r, _ := fresh(t)
	const mode = uint32(os.ModeSymlink | 0777)
	for _, aliasMode := range []uint32{mode, 0600} {
		w := r.Begin(t.Context(), "web", "server", "root", Nonce())
		must(t, w.Add(Entry{Kind: "symlink", Path: []byte("link"), Link: []byte("missing"), Mode: mode}, nil))
		must(t, w.Add(Entry{Kind: "hardlink", Path: []byte("alias"), Link: []byte("link"), Mode: aliasMode}, nil))
		snap, err := w.Finish()
		if aliasMode != mode {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("mismatched alias type: %v", err)
			}
			continue
		}
		must(t, err)
		if snap.Count != 2 || snap.LogicalBytes != 0 || snap.Bytes != 0 {
			t.Fatalf("incorrect symlink accounting: %+v", snap)
		}
	}
}
