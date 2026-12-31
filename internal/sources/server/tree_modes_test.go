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

func TestSymlinkModeBits(t *testing.T) {
	for flag, bits := range map[os.FileMode]uint32{os.ModeSetuid: 04000, os.ModeSetgid: 02000, os.ModeSticky: 01000} {
		if got := symlinkMode(os.ModeSymlink | flag | 0777); got != bits|0777 {
			t.Errorf("mode for %s: got %04o, want %04o", flag, got, bits|0777)
		}
	}
}

func TestRestoreSymlinkRejectsReplacedParent(t *testing.T) {
	for _, alias := range []bool{false, true} {
		dest := t.TempDir() + "/restore"
		// A directory restored earlier can change before its child metadata is applied.
		// Both paths stay inside the isolated restore root.
		err := Restore(t.Context(), dest, func(add Sink) error {
			for _, dir := range []string{".", "parent"} {
				ok(t, add(repo.Entry{Kind: "dir", Path: []byte(dir), Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}, nil))
			}
			ok(t, os.Rename(dest+"/parent", dest+"/moved"))
			if alias {
				ok(t, os.Symlink("moved", dest+"/parent"))
			}
			return add(repo.Entry{Kind: "symlink", Path: []byte("parent/link"), Link: []byte("target"), Mode: uint32(os.ModeSymlink | 0777), UID: os.Getuid(), GID: os.Getgid()}, nil)
		})
		bad(t, err)
		if _, e := os.Lstat(dest + "/moved/link"); !os.IsNotExist(e) {
			t.Fatalf("unexpected link in moved directory: %v", e)
		}
	}
}
