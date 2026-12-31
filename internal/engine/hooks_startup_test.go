package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/state"
)

func TestStartupCleansBeforeDiskReserve(t *testing.T) {
	c := hookConfig(t)
	c.Limits.Disk.Reserve = "10000000GiB"
	marker := t.TempDir() + "/resumed"
	v := c.Sources["web"].Server
	v.Hooks.After = []string{"/usr/bin/touch", marker}
	b, err := json.Marshal(v)
	must(t, err)
	path := c.Runtime.State + "/cleanup-web.json"
	must(t, os.WriteFile(path, b, 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, err := Open(ctx, c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	release, err := state.Lock(c.Runtime.State, "scheduler", true)
	must(t, err)
	err = a.Serve(ctx)
	release()
	if !errors.Is(err, state.ErrBusy) {
		t.Fatalf("expected scheduler conflict, got %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("recovered without scheduler lock", err)
	}
	ready := make(chan struct{})
	err = ServeWithReady(ctx, a, ready)
	if err == nil || !strings.Contains(err.Error(), "insufficient free space") {
		t.Fatalf("expected disk reserve failure, got %v", err)
	}
	select {
	case <-ready:
		t.Fatal("started scheduling while under reserve")
	default:
	}
	_, err = os.Stat(marker)
	must(t, err)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("journal remained after startup cleanup", err)
	}
}
