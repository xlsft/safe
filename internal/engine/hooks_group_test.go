package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestCancelStopsHookGroupBeforeCleanup(t *testing.T) {
	c := hookConfig(t)
	s := c.Sources["web"]
	d := t.TempDir()
	// The shell waits for a child that would stop the service after cleanup
	// if cancellation killed only the outer process.
	child := d + "/stop"
	must(t, os.WriteFile(child, []byte(`#!/bin/sh
echo $$ > "$1/started"
while [ ! -f "$1/release" ] && [ -d "$1" ]; do sleep 0.05; done
echo stopped >> "$1/events"
`), 0700))
	s.Server.Hooks.Before = []string{"/bin/sh", "-c", `"$1/stop" "$1"; echo done`, "_", d}
	s.Server.Hooks.After = []string{"/bin/sh", "-c", `
if kill -0 "$(cat "$1/started")" 2>/dev/null; then echo alive >> "$1/events"; fi
echo resumed >> "$1/events"
`, "_", d}
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- a.capture(ctx, c, "web", s, func(repo.Entry, io.Reader) error { return nil })
	}()
	for {
		if b, _ := os.ReadFile(d + "/started"); len(b) > 0 {
			break
		}
		select {
		case err := <-result:
			t.Fatal("preparation returned before the child started", err)
		case <-ctx.Done():
			t.Fatal("child did not start")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	err = <-result
	must(t, os.WriteFile(d+"/release", nil, 0600))
	if err == nil || errors.Is(err, errCleanup) {
		t.Fatal("expected cancelled preparation and successful cleanup", err)
	}
	must(t, a.Cleanup(t.Context(), "web"))
	events, err := os.ReadFile(d + "/events")
	must(t, err)
	if string(events) != "resumed\n" {
		t.Fatalf("child survived until cleanup: %s", events)
	}
}

func TestCleanupWaitsForOutstandingLocalGroup(t *testing.T) {
	c := hookConfig(t)
	s := c.Sources["web"]
	d := t.TempDir()
	s.Server.Hooks.Before = []string{"/bin/sh", "-c", `
(while [ -d "$1" ] && [ ! -f "$1/release" ]; do sleep 0.05; done) &
`, "_", d}
	s.Server.Hooks.After = []string{"/bin/sh", "-c", `: > "$1/resumed"`, "_", d}
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	err = a.capture(t.Context(), c, "web", s, func(repo.Entry, io.Reader) error { return nil })
	must(t, a.Close())
	if !errors.Is(err, errCleanup) {
		t.Fatalf("expected pending cleanup, got %v", err)
	}
	// A new coordinator must not race a surviving process either.
	restart, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer restart.Close()
	reject(t, restart.Cleanup(t.Context(), "web"))
	if _, err := os.Stat(d + "/resumed"); !os.IsNotExist(err) {
		t.Fatal("premature cleanup", err)
	}
	must(t, os.WriteFile(d+"/release", nil, 0600))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := restart.Cleanup(t.Context(), "web"); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, err = os.Stat(d + "/resumed")
	must(t, err)
}
