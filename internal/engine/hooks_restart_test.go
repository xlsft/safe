package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/state"
)

// Kill only the coordinator. A foreground command in its own process group
// can still stop a service after a replacement coordinator starts.
func TestRestartWithLiveHook(t *testing.T) {
	if dir := os.Getenv("SAFE_TEST_HOOK_DIR"); dir != "" {
		restartWithLiveHook(t, dir, os.Getenv("SAFE_TEST_HOOK_PHASE"), true)
		return
	}
	for _, phase := range []string{"before", "after", "retry"} {
		t.Run(phase, func(t *testing.T) {
			restartWithLiveHook(t, t.TempDir(), phase, false)
		})
	}
}

func restartWithLiveHook(t *testing.T, dir, phase string, worker bool) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	delete(c.Sources, "uploads")
	c.Runtime.State, c.Runtime.Cache = dir+"/state", dir+"/cache"
	s := c.Sources["web"]
	s.Server = &config.Server{Local: true, Root: dir + "/src"}
	block := `
if mkdir "$1/entered"; then
    while [ -d "$1" ] && [ ! -e "$1/release" ]; do sleep 0.02; done
    echo finished >> "$1/events"
fi
`
	resume := `echo resumed >> "$1/events"`
	if phase == "before" {
		s.Server.Hooks.Before = []string{"/bin/sh", "-c", block, "_", dir}
	} else {
		// Force capture to take the deferred cleanup path.
		s.Server.Hooks.Before = []string{"/usr/bin/false"}
		resume = block + resume
	}
	s.Server.Hooks.After = []string{"/bin/sh", "-c", resume, "_", dir}
	c.Sources["web"] = s
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	journal := c.Runtime.State + "/cleanup-web.json"
	if worker {
		if phase == "retry" {
			b, err := json.Marshal(s.Server)
			must(t, err)
			must(t, os.MkdirAll(c.Runtime.State, 0700))
			must(t, os.WriteFile(journal, b, 0600))
			t.Fatal(a.Cleanup(t.Context(), "web"))
		}
		unlock, err := state.Lock(c.Runtime.State, "run-web", true)
		must(t, err)
		defer unlock()
		t.Fatal(a.capture(t.Context(), c, "web", s, nil))
	}

	must(t, os.Mkdir(dir+"/src", 0700))
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestartWithLiveHook$")
	cmd.Env = append(os.Environ(), "SAFE_TEST_HOOK_DIR="+dir, "SAFE_TEST_HOOK_PHASE="+phase)
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(dir + "/entered"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hook did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, cmd.Process.Kill())
	_ = cmd.Wait()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- ServeWithReady(ctx, a, ready) }()
	select {
	case <-ready:
		cancel()
		must(t, <-done)
	case err := <-done:
		t.Fatal("startup failed", err)
	case <-ctx.Done():
		t.Fatal("startup timed out")
	}
	if _, err := os.Stat(journal); err != nil {
		t.Fatal("startup cleared a live hook's journal", err)
	}
	if err := a.Cleanup(t.Context(), "web"); !errors.Is(err, state.ErrBusy) {
		t.Fatal("manual cleanup raced a live hook", err)
	}
	if _, err := os.Stat(dir + "/events"); !os.IsNotExist(err) {
		t.Fatal("premature cleanup", err)
	}

	must(t, os.WriteFile(dir+"/release", nil, 0600))
	deadline = time.Now().Add(5 * time.Second)
	for {
		err := a.Cleanup(t.Context(), "web")
		if err == nil {
			break
		}
		if !errors.Is(err, state.ErrBusy) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, err := os.ReadFile(dir + "/events")
	must(t, err)
	want := "finished\nresumed\n"
	if phase != "before" {
		want += "resumed\n" // Retry the interrupted idempotent cleanup.
	}
	if string(got) != want {
		t.Fatalf("hook order = %q, want %q", got, want)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatal("journal remained after retry", err)
	}
}

func TestHookLockUnavailable(t *testing.T) {
	c := hookConfig(t)
	s := c.Sources["web"]
	s.Server.Hooks.Before = []string{"/usr/bin/false"}
	s.Server.Hooks.After = []string{"/usr/bin/true"}
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	unlock, err := state.Lock(c.Runtime.State, "hook-web", true)
	must(t, err)
	defer unlock()
	if err := a.capture(t.Context(), c, "web", s, nil); !errors.Is(err, state.ErrBusy) {
		t.Fatal("capture ignored hook lock", err)
	}
	if _, err := os.Stat(c.Runtime.State + "/cleanup-web.json"); !os.IsNotExist(err) {
		t.Fatal("busy capture created journal", err)
	}
}
