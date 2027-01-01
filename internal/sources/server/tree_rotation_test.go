package server

import (
	"io"
	"os"
	"runtime"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestCaptureMetadataUnderRotatedRoot(t *testing.T) {
	base := t.TempDir()
	paths := []string{"/dir", "/dir/file", "/link"}
	for _, version := range []string{"live", "next"} {
		dir := base + "/" + version
		ok(t, os.MkdirAll(dir+"/dir", 0700))
		ok(t, os.WriteFile(dir+"/a", nil, 0600))
		ok(t, os.WriteFile(dir+"/dir/file", []byte(version), 0600))
		ok(t, os.Symlink("dir/file", dir+"/link"))
		for _, path := range paths {
			if path == "/link" && runtime.GOOS == "linux" {
				continue // Linux does not allow user attributes on symlinks.
			}
			if err := unix.Lsetxattr(dir+path, "user.build", []byte(version), 0); err == unix.ENOTSUP {
				t.Skip("extended attributes unavailable")
			} else {
				ok(t, err)
			}
		}
	}
	dest := base + "/restore"
	ok(t, Restore(t.Context(), dest, func(add Sink) error {
		return Capture(t.Context(), config.Server{Root: base + "/live"}, func(entry repo.Entry, rd io.Reader) error {
			if string(entry.Path) == "a" {
				ok(t, os.Rename(base+"/live", base+"/old"))
				ok(t, os.Rename(base+"/next", base+"/live"))
			}
			return add(entry, rd)
		})
	}))
	data, err := os.ReadFile(dest + "/link")
	ok(t, err)
	if string(data) != "live" {
		t.Fatalf("captured replacement data %q", data)
	}
	for _, path := range paths {
		got, err := attrs(dest + path)
		ok(t, err)
		want := "live"
		if path == "/link" && runtime.GOOS == "linux" {
			want = ""
		}
		if string(got["user.build"]) != want {
			t.Errorf("%s has build %q, want %q", path, got["user.build"], want)
		}
	}
}

func TestCaptureRejectsRootReplacedDuringInventory(t *testing.T) {
	base := t.TempDir()
	src := base + "/live"
	ok(t, os.Mkdir(src, 0700))
	err := captureTree(t.Context(), config.Server{Root: src}, func(repo.Entry, io.Reader) error {
		t.Fatal("emitted a root with a stale mount inventory")
		return nil
	}, func(path string) (map[string]bool, error) {
		ok(t, os.Rename(path, base+"/old"))
		return nil, os.Mkdir(path, 0700)
	})
	bad(t, err)
}

func TestCaptureClosedMetadataDescriptor(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "metadata")
	ok(t, err)
	ok(t, f.Close())
	bad(t, captureMetadata(f, &repo.Entry{}))
}
