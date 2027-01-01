package server

import (
	"io"
	"os"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestCaptureRejectsFIFOWithoutWriter(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	ok(t, err)
	defer root.Close()
	ok(t, os.WriteFile(dir+"/file", nil, 0600))
	info, err := root.Lstat("file")
	ok(t, err)
	ok(t, root.Rename("file", "old"))
	ok(t, unix.Mkfifo(dir+"/file", 0600))

	done := make(chan error, 1)
	go func() {
		done <- captureFile(root, "file", info, repo.Entry{}, func(repo.Entry, io.Reader) error {
			t.Error("passed FIFO to sink")
			return nil
		})
	}()
	select {
	case err := <-done:
		bad(t, err)
	case <-time.After(time.Second):
		// Release a blocked open before finishing the test.
		writer, err := os.OpenFile(dir+"/file", os.O_RDWR|unix.O_NONBLOCK, 0)
		ok(t, err)
		defer writer.Close()
		t.Fatalf("open waited for a FIFO writer: %v", <-done)
	}
}
