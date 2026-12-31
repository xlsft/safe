package server

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestCaptureRejectsExplicitFIFO(t *testing.T) {
	src := t.TempDir()
	ok(t, os.Mkdir(src+"/data", 0700))
	ok(t, os.WriteFile(src+"/data/file", nil, 0600))
	ok(t, unix.Mkfifo(src+"/data/events", 0600))

	v := config.Server{Root: src, Include: []string{"/data/file", "/data/events"}}
	err := Capture(t.Context(), v, discard)
	if err == nil || !strings.Contains(err.Error(), "unsupported") || !strings.Contains(err.Error(), "/data/events") {
		t.Fatalf("expected an unsupported include error for the FIFO, got %v", err)
	}

	v.Include = []string{"/data"}
	ok(t, Capture(t.Context(), v, func(entry repo.Entry, r io.Reader) error {
		if string(entry.Path) == "data/events" {
			t.Fatal("captured an incidental FIFO")
		}
		return discard(entry, r)
	}))
}

func TestCaptureRejectsChangedEntryType(t *testing.T) {
	for _, kind := range []string{"directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			src := t.TempDir()
			ok(t, os.WriteFile(src+"/a", nil, 0600))
			ok(t, os.WriteFile(src+"/b", nil, 0600))
			v := config.Server{Root: src, Include: []string{"/a", "/b"}}
			err := Capture(t.Context(), v, func(entry repo.Entry, r io.Reader) error {
				switch string(entry.Path) {
				case "a":
					// WalkDir has already listed both files.
					ok(t, os.Remove(src+"/b"))
					if kind == "directory" {
						ok(t, os.Mkdir(src+"/b", 0700))
						ok(t, os.WriteFile(src+"/b/child", nil, 0600))
					} else {
						ok(t, os.Symlink("a", src+"/b"))
					}
				case "b":
					t.Fatal("emitted a replacement entry from a stale listing")
				}
				return discard(entry, r)
			})
			if err == nil || !strings.Contains(err.Error(), "type changed") {
				t.Fatalf("expected a change of type error, got %v", err)
			}
		})
	}
}

func TestCaptureSkipsPrivateFileAliases(t *testing.T) {
	src := t.TempDir()
	ok(t, os.WriteFile(src+"/key", []byte("private"), 0600))
	ok(t, os.Link(src+"/key", src+"/alias"))
	key, err := os.Stat(src + "/key")
	ok(t, err)
	ok(t, captureTree(t.Context(), config.Server{Root: src}, func(entry repo.Entry, _ io.Reader) error {
		if string(entry.Path) != "." {
			t.Fatalf("captured private file under %s", entry.Path)
		}
		return nil
	}, mounts, key))
}

func TestCaptureFailsWhenMetadataPathDisappears(t *testing.T) {
	parent := t.TempDir()
	src := parent + "/root"
	ok(t, os.Mkdir(src, 0700))
	// The open root still works, but path-based metadata reads must fail.
	err := captureTree(t.Context(), config.Server{Root: src}, discard, func(path string) (map[string]bool, error) {
		return nil, os.Rename(path, parent+"/moved")
	})
	if !os.IsNotExist(err) {
		t.Fatalf("expected missing metadata path error, got %v", err)
	}
}
