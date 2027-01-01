package server

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestProbeLocalAccess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := t.TempDir()
	a := Access{Server: config.Server{Root: root, Local: true}}
	if err := a.ProbeLocal(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	a.Server.Include = []string{"/key"}
	ok(t, os.WriteFile(root+"/key", nil, 0000))
	if os.Geteuid() != 0 {
		if err := a.ProbeLocal(t.Context()); !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
	}
	ok(t, os.Chmod(root+"/key", 0600))
	ok(t, a.ProbeLocal(t.Context()))
	a.Server.Exclude = []string{"/key"}
	bad(t, a.ProbeLocal(t.Context()))
	if runtime.GOOS == "linux" {
		// A file under a pseudo filesystem exists but the walker prunes it.
		a.Server = config.Server{Root: "/", Local: true, Include: []string{"/proc/self"}}
		bad(t, a.ProbeLocal(t.Context()))
	}
}
