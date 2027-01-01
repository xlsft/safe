package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/network"
	"github.com/xlsft/safe/internal/secret"
)

func TestCancelKeepsReplacement(t *testing.T) {
	d := t.TempDir()
	t.Setenv("SAFE_HOME", d+"/client")
	t.Setenv("SAFE_CLIENT_IDENTITY", d+"/key")
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	must(t, err)
	defer l.Close()
	chain, _, err := secret.ClientFiles()
	must(t, err)
	must(t, chain.Init())
	profile := network.Profile{Network: "demo", Parent: "vault", URL: "https://" + l.Addr().String(), Certificate: network.NewIdentity().Certificate}
	b, err := json.Marshal(login{profile, network.NewIdentity()})
	must(t, err)
	must(t, chain.Put("demo", b))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	dst := dir + "/snapshot.tar"
	download := func(path string) error {
		return run(ctx, []string{"download", "web/tree@latest", "--into", path, "--all", "--network", "demo"}, io.Discard)
	}
	if err := download(dir + "/missing/file"); !os.IsNotExist(err) {
		t.Fatalf("missing parent: %v", err)
	}
	must(t, os.Symlink("loop", d+"/loop"))
	if err := download(d + "/loop/file"); err == nil {
		t.Fatal("accepted invalid parent")
	}
	done := make(chan error, 1)
	go func() { done <- download(dst) }()
	must(t, l.SetDeadline(time.Now().Add(4*time.Second)))
	c, err := l.Accept()
	must(t, err)
	defer c.Close()
	// A different export completes at the same location while this one is blocked.
	must(t, os.WriteFile(dst+".new", []byte("completed archive"), 0600))
	must(t, os.Rename(dst+".new", dst))
	cancel()
	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("wanted cancellation, got %v", err)
	}
	b, err = os.ReadFile(dst)
	if err != nil || string(b) != "completed archive" {
		t.Fatalf("replacement missing: %v", err)
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 1 {
		t.Fatalf("unexpected partial files: %v", entries)
	}
}
