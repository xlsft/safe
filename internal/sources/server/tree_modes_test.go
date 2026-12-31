package server

import (
	"os"
	"runtime"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestRestoreSymlinkMode(t *testing.T) {
	dest := t.TempDir() + "/restore"
	target := t.TempDir() + "/external"
	ok(t, os.WriteFile(target, nil, 0600))
	err := Restore(t.Context(), dest, func(s Sink) error {
		if err := s(repo.Entry{Kind: "dir", Path: []byte("."), UID: os.Getuid(), GID: os.Getgid(), Mode: 0700}, nil); err != nil {
			return err
		}
		return s(repo.Entry{Kind: "symlink", Path: []byte("link"), Link: []byte(target), UID: os.Getuid(), GID: os.Getgid(), Mode: uint32(os.ModeSymlink | 0700)}, nil)
	})
	if runtime.GOOS == "darwin" {
		ok(t, err)
		link, err := os.Lstat(dest + "/link")
		ok(t, err)
		if link.Mode().Perm() != 0700 {
			t.Errorf("restored link mode %o, want 0700", link.Mode().Perm())
		}
	} else if err == nil || !strings.Contains(err.Error(), "symlink mode") {
		t.Errorf("expected unsupported symlink mode error, got %v", err)
	}
	info, err := os.Stat(target)
	ok(t, err)
	if info.Mode().Perm() != 0600 {
		t.Errorf("modified external target mode to %o", info.Mode().Perm())
	}
}
