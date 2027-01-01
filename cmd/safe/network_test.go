package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/network"
)

func setupNetworkCommands(t *testing.T) (string, network.Reply) {
	t.Helper()
	d := setupS3(t)
	t.Setenv("SAFE_HOME", d+"/client")
	t.Setenv("SAFE_CLIENT_IDENTITY", d+"/device-key")
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	addr := l.Addr().String()
	l.Close()
	initial, e := os.ReadFile("safe.yaml")
	must(t, e)
	// Use the initialized archive from setupS3. The client changes no YAML.
	parent := "node: {name: vault, listen: \"" + addr + "\"}\nreceive: {archive: {to: archive, allow: [web/tree]}}\n" + strings.Replace(string(initial), "sources: [web]", "sources: [web, web/tree]", 1)
	must(t, os.WriteFile("parent.yaml", []byte(parent), 0600))
	child := fmt.Sprintf(`node: {name: web, parent: vault, network: demo}
runtime: {state: %[1]s/peer, cache: %[1]s/scratch}
sources:
  tree:
    server: {local: true, root: %[1]s/source}
    schedule: {cron: "0 2 * * *"}
    to: {parent: archive}
`, d)
	must(t, os.WriteFile("child.yaml", []byte(child), 0600))
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	count := 0
	t.Cleanup(func() {
		cancel()
		for range count {
			must(t, <-done)
		}
	})
	for _, path := range []string{"parent.yaml", "child.yaml"} {
		count++
		go func() { done <- run(ctx, []string{"serve", "-c", path}, io.Discard) }()
		waitFor(t, func() bool { return run(ctx, []string{"network", "identity", "-c", path}, io.Discard) == nil })
	}
	rejected(t, "status")
	rejected(t, "node", "add", "bad")
	rejected(t, "network", "create", "new")
	token := invoke(t, "network", "create", "demo", "-c", "parent.yaml")
	var vault network.Reply
	must(t, json.Unmarshal(invoke(t, "network", "identity", "-c", "parent.yaml"), &vault))
	stdin(t, string(token))
	rejected(t, "login", "https://"+addr, "--pin", "wrong")
	stdin(t, string(token))
	invoke(t, "login", "https://"+addr, "--pin", vault.Device)
	if string(invoke(t, "network", "ls")) != "[\"demo\"]\n" {
		t.Fatal("client profiles")
	}
	rejected(t, "network", "use", "missing")
	invoke(t, "network", "use", "demo")
	var r network.Reply
	must(t, json.Unmarshal(invoke(t, "network", "identity", "-c", "child.yaml"), &r))
	ticket := invoke(t, "network", "invite", "web", "--id", r.Device)
	stdin(t, string(ticket))
	invoke(t, "network", "join", "-c", "child.yaml", "--pin", vault.Device)
	invoke(t, "nodes")
	return d, r
}

func TestNetworkCommands(t *testing.T) {
	d, r := setupNetworkCommands(t)
	invoke(t, "run", "tree", "-c", "child.yaml")
	invoke(t, "status", "web/tree")
	invoke(t, "snapshots", "web/tree")
	invoke(t, "download", "web/tree@latest", "--all", "--into", "snapshot.tar")
	rejected(t, "download", "web/tree@latest", "--all", "--into", "snapshot.tar")
	rejected(t, "download", "web/tree@latest", "--path", "/missing", "--into", "partial")
	if _, e := os.Stat("partial"); !os.IsNotExist(e) {
		t.Fatal("partial download retained")
	}
	rejected(t, "restore", "web/tree@latest", "--into", "arbitrary")
	invoke(t, "prune", "--remote", "archive")
	user := invoke(t, "user", "invite", "ben", "--on", "web/tree", "--allow", "status,run", "--access", "30d", "--ttl", "15m")
	rejected(t, "user", "invite", "ben", "--on", "web/tree", "--allow", "bogus")
	rejected(t, "user", "invite", "ben", "--access", "-1d")
	rejected(t, "user", "invite", "ben", "--ttl", "broken")
	invoke(t, "members")
	invoke(t, "network", "revoke", r.Device)
	rejected(t, "run", "tree", "-c", "child.yaml")
	t.Setenv("SAFE_HOME", d+"/other")
	t.Setenv("SAFE_CLIENT_IDENTITY", d+"/other-key")
	stdin(t, string(user))
	invoke(t, "login")
	invoke(t, "status")
	rejected(t, "snapshots", "web/tree")
	rejected(t, "share", "web/tree@latest", "--all")
	rejected(t, "approve", "web/tree", "id")
	rejected(t, "download", "web/tree@latest", "--all", "--into", "forbidden")
}
