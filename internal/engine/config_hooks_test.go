package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestCaptureChecksHookPermission(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	c.Runtime.State = t.TempDir()
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	// Exercise the final check independently of admission and snapshotting.
	s := config.Source{Server: &config.Server{Local: true, Root: t.TempDir()}}
	s.Server.Hooks.Before = []string{"/usr/bin/false"}
	if err := a.capture(t.Context(), c, "web", s, nil); err == nil || !strings.Contains(err.Error(), "hooks disabled") {
		t.Fatal("capture did not enforce opt-in", err)
	}
}
