package server

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// Exercise the container-init path without requiring a PID namespace.
// This child stands in for a hook grandchild adopted by the coordinator.
func TestReapHookGroup(t *testing.T) {
	r, w, err := os.Pipe()
	ok(t, err)
	defer r.Close()
	defer w.Close()
	p, err := os.StartProcess("/bin/sh", []string{"sh", "-c", "read line"}, &os.ProcAttr{
		Files: []*os.File{r},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	ok(t, err)
	defer p.Release()
	if !groupActive(p.Pid, true) {
		t.Fatal("reported a live child as stopped")
	}
	ok(t, w.Close())
	deadline := time.Now().Add(5 * time.Second)
	for groupActive(p.Pid, true) {
		if time.Now().After(deadline) {
			t.Fatal("did not reap hook group")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
