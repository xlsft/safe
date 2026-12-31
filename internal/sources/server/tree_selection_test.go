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
