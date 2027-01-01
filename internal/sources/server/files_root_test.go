package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestFilesRootFIFO(t *testing.T) {
	path := t.TempDir() + "/root"
	ok(t, unix.Mkfifo(path, 0600))
	a := Access{Server: config.Server{Local: true, Root: path}}
	req, err := json.Marshal(request{Version: 1, Root: path})
	ok(t, err)
	for name, run := range map[string]func(context.Context) error{
		"plan":    a.ProbeLocal,
		"capture": func(ctx context.Context) error { return a.Capture(ctx, discard) },
		"ssh":     func(ctx context.Context) error { return Read(ctx, bytes.NewReader(req), io.Discard) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- run(ctx) }()
			select {
			case err := <-done:
				if !errors.Is(err, unix.ENOTDIR) {
					t.Fatalf("FIFO root error = %v, want ENOTDIR", err)
				}
			case <-ctx.Done():
				// Release a blocked open so a regression cannot hang the suite.
				w, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
				ok(t, err)
				defer w.Close()
				t.Fatalf("waited for a FIFO writer: %v", <-done)
			}
		})
	}
}

func TestFilesFIFOSelection(t *testing.T) {
	dir := t.TempDir()
	ok(t, unix.Mkfifo(dir+"/pipe", 0600))
	ok(t, os.Symlink("pipe", dir+"/link"))
	a := Access{Server: config.Server{Local: true, Root: dir}}

	// A link to a FIFO is captured as a link. Selecting the FIFO itself fails.
	a.Server.Include = []string{"/link"}
	ok(t, a.ProbeLocal(t.Context()))
	ok(t, a.Capture(t.Context(), discard))
	a.Server.Include = []string{"/pipe"}
	bad(t, a.ProbeLocal(t.Context()))
	bad(t, a.Capture(t.Context(), discard))
}
