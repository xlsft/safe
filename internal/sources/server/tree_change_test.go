package server

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestCaptureRejectsRewriteWithPreservedMtime(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/item"
	mtime := time.Unix(1600000000, 0)
	write := func(value string) unix.Timespec {
		ok(t, os.WriteFile(path, []byte(value), 0600))
		ok(t, os.Chtimes(path, mtime, mtime))
		var st unix.Stat_t
		ok(t, unix.Stat(path, &st))
		return st.Ctim
	}
	initial := write("aaaa")
	err := Capture(t.Context(), config.Server{Root: dir}, func(entry repo.Entry, rd io.Reader) error {
		if entry.Kind != "file" {
			return nil
		}
		var buf [4]byte
		_, err := io.ReadFull(rd, buf[:2])
		ok(t, err)
		// A filesystem clock tick can span several writes.
		deadline := time.Now().Add(2 * time.Second)
		for write("bbbb") == initial {
			if time.Now().After(deadline) {
				t.Fatal("fixture ctime did not change")
			}
			time.Sleep(time.Millisecond)
		}
		_, err = io.ReadFull(rd, buf[2:])
		ok(t, err)
		if string(buf[:]) != "aabb" {
			t.Fatalf("expected a mixed read, got %q", buf)
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "file changed during capture: item") {
		t.Fatalf("expected rejection of mixed contents, got %v", err)
	}
}
