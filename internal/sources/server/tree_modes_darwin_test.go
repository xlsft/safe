package server

import (
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestRestoreSymlinkSpecialMode(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	ok(t, os.Symlink("missing", src+"/link"))
	ok(t, unix.Fchmodat(unix.AT_FDCWD, src+"/link", 07700, unix.AT_SYMLINK_NOFOLLOW))
	want, err := os.Lstat(src + "/link")
	ok(t, err)
	ok(t, Restore(t.Context(), dest, func(s Sink) error {
		return Capture(t.Context(), config.Server{Root: src}, s)
	}))
	got, err := os.Lstat(dest + "/link")
	ok(t, err)
	if got.Mode() != want.Mode() {
		t.Fatalf("restored link mode %s, want %s", got.Mode(), want.Mode())
	}
}
