package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/sources/server"
)

func TestSSHSelection(t *testing.T) {
	// Keep the fingerprint of snapshots written with an inline login.
	const legacy = "6d057e5a941e67de78f81107bf400802459df5fb084e5f54896cfbfaedf8a05f"
	path := t.TempDir() + "/safe.yaml"
	fingerprint := func(destination string) string {
		t.Helper()
		plan := fmt.Sprintf(`stores:
  archive:
    s3: {profile: default, bucket: ssh-archive}
    repository: {identity: {file: /tmp/key}}
sources:
  remote:
    to: archive
    schedule: {every: 1h}
    server: {%s, port: 2222, root: /tmp/data, include: [/in], exclude: [/in/logs]}
`, destination)
		must(t, os.WriteFile(path, []byte(plan), 0600))
		c, err := config.Load(path)
		must(t, err)
		return selection(c.Sources["remote"])
	}
	for _, destination := range []string{"host: backup@peer", "host: peer, user: backup"} {
		if got := fingerprint(destination); got != legacy {
			t.Errorf("%s: got %s, want legacy fingerprint %s", destination, got, legacy)
		}
	}
	for _, destination := range []string{"host: alternate@peer", "host: peer, user: alternate", "host: peer"} {
		if fingerprint(destination) == legacy {
			t.Errorf("%s: login change did not affect the fingerprint", destination)
		}
	}
}

func TestSSHLoginChangeHeld(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	s := f.Config().Sources["web"].Server
	// Replay identical data for each login through a local stand-in for SSH.
	var stream bytes.Buffer
	req := fmt.Sprintf(`{"Version":1,"Root":%q}`, s.Root)
	must(t, server.Read(ctx, strings.NewReader(req), &stream))
	must(t, os.WriteFile(f.dir+"/ssh.stream", stream.Bytes(), 0600))
	must(t, os.WriteFile(f.dir+"/ssh", []byte("#!/bin/sh\ncat >/dev/null\ncat \"$0.stream\"\n"), 0700))
	t.Setenv("PATH", f.dir+":"+os.Getenv("PATH"))

	s.Local, s.Host = false, "backup@peer"
	_, err := f.Run(ctx, "web")
	must(t, err)
	s.Host, s.User = "peer", "backup"
	baseline, err := f.Run(ctx, "web")
	must(t, err)
	s.User = "alternate"
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) || held.Reason != "selection_changed" || held.Baseline != baseline.ID {
		t.Fatalf("changed login: reason=%q baseline=%q err=%v", held.Reason, held.Baseline, err)
	}
	s.User = "backup"
	reject(t, f.Review(ctx, "web", held.ID, true))
	s.Host, s.User = "alternate@peer", ""
	must(t, f.Review(ctx, "web", held.ID, true))
}
