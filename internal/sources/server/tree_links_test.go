package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestSymlinkHardlinkRoundTrip(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	ok(t, os.Mkdir(src+"/dir", 0700))
	ok(t, os.Symlink("missing", src+"/dir/link"))
	ok(t, unix.Linkat(unix.AT_FDCWD, src+"/dir/link", unix.AT_FDCWD, src+"/other", 0))
	req, err := json.Marshal(request{Version: 1, Root: src})
	ok(t, err)
	var wire bytes.Buffer
	ok(t, Read(t.Context(), bytes.NewReader(req), &wire))
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return receive(&wire, s) }))

	first, err := os.Lstat(dest + "/dir/link")
	ok(t, err)
	other, err := os.Lstat(dest + "/other")
	ok(t, err)
	target, err := os.Readlink(dest + "/other")
	ok(t, err)
	if !os.SameFile(first, other) || target != "missing" {
		t.Fatalf("lost symlink hard link: %v, %v, target %q", first, other, target)
	}
}

func TestRestoreRejectsMismatchedHardlinkType(t *testing.T) {
	err := Restore(t.Context(), t.TempDir()+"/restore", func(s Sink) error {
		for _, v := range []repo.Entry{
			{Kind: "dir", Path: []byte("."), Mode: 0700},
			{Kind: "file", Path: []byte("file"), Mode: 0600},
			{Kind: "hardlink", Path: []byte("alias"), Link: []byte("file"), Mode: uint32(os.ModeSymlink | 0777)},
		} {
			v.UID, v.GID = os.Getuid(), os.Getgid()
			if err := s(v, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if !errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("accepted hard link with mismatched type: %v", err)
	}
}
