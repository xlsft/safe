package network

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/state"
)

func TestStartupCleanupWithBusyListener(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer occupied.Close()
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	delete(c.Sources, "uploads")
	d, err := os.MkdirTemp("/tmp", "safe-port-")
	must(t, err)
	defer os.RemoveAll(d)
	c.Runtime.State, c.Runtime.Cache = d, t.TempDir()
	c.Node = &config.Node{Name: "host", Listen: occupied.Addr().String()}
	s := c.Sources["web"].Server
	*s = config.Server{Local: true, Root: t.TempDir()}
	s.Hooks.After = []string{"/bin/sh", "-c", `sleep 0.2; touch "$1"`, "_", d + "/resumed"}
	a, err := engine.Open(t.Context(), c, engine.Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	journal := d + "/cleanup-web.json"
	b, err := json.Marshal(s)
	must(t, err)
	must(t, os.WriteFile(journal, b, 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Startup failure before readiness must return without starting listeners.
	unlock, err := state.Lock(d, "scheduler", true)
	must(t, err)
	err = Serve(ctx, a)
	unlock()
	if !errors.Is(err, state.ErrBusy) {
		t.Fatal("expected scheduler conflict", err)
	}
	if err := Serve(ctx, a); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatal("expected listener conflict", err)
	}
	if _, err := os.Stat(d + "/resumed"); err != nil {
		t.Fatal("startup cancelled cleanup", err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatal("journal remained after cleanup", err)
	}
}
