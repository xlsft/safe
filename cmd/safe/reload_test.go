package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestServeReloadLogging(t *testing.T) {
	// Keep real SIGHUP delivery and process-wide logging isolated from other tests.
	if os.Getenv("SAFE_TEST_LOG_WORKER") == "1" {
		os.Args = []string{"safe", "serve"}
		main()
		return
	}

	d := t.TempDir()
	write := func(format, level, state string) {
		t.Helper()
		plan := fmt.Sprintf(`runtime: {state: %[1]s/%[4]s, cache: %[1]s/cache, log: {format: %[2]s, level: %[3]s}}
stores: {archive: {s3: {bucket: example, profile: default}, repository: {identity: {env: NEVER_USED}}}}
sources: {demo: {server: {local: true, root: /none}, to: archive, schedule: {every: 24h}}}
`, d, format, level, state)
		must(t, os.WriteFile(d+"/safe.yaml", []byte(plan), 0600))
	}
	write("json", "error", "state")
	log, err := os.Create(d + "/stderr")
	must(t, err)
	defer log.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServeReloadLogging$")
	cmd.Dir = d
	cmd.Env = append(os.Environ(), "SAFE_TEST_LOG_WORKER=1")
	cmd.Stderr = log
	must(t, cmd.Start())
	defer func() {
		cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			b, _ := os.ReadFile(log.Name())
			t.Logf("serve stderr: %s", b)
		}
	}()
	waitFor(t, func() bool {
		_, err := os.Stat(d + "/state/ticks/run-demo.json")
		return err == nil
	})

	reload := func(want string) {
		t.Helper()
		must(t, cmd.Process.Signal(syscall.SIGHUP))
		waitFor(t, func() bool {
			b, err := os.ReadFile(log.Name())
			must(t, err)
			return strings.Contains(string(b), want)
		})
	}
	write("text", "info", "state")
	reload(`level=INFO msg="plan reloaded"`)
	write("json", "error", "changed")
	reload(`level=ERROR msg="reload rejected"`)
	write("json", "info", "state")
	reload(`"level":"INFO","msg":"plan reloaded"`)
}
