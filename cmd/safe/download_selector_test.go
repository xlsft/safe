package main

import (
	"archive/tar"
	"io"
	"os"
	"strings"
	"testing"
)

func TestDownloadSelectorInvalidUTF8(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("SAFE_HOME", dir)
	for _, args := range [][]string{
		{"download", "web/tree@latest", "--path", "/caf\xe9", "--into", "out.tar"},
		{"share", "web/tree@latest", "--path=/caf\xe9"},
		{"share", "web@latest", "--path", "/caf\xe9"},
	} {
		err := run(t.Context(), args, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--path") ||
			!strings.Contains(err.Error(), "UTF-8") {
			t.Errorf("%q: want --path encoding error before setup, got %v", args, err)
		}
	}
}

func TestDownloadSelectorReplacementCharacter(t *testing.T) {
	setupNetworkCommands(t)
	const name = "caf\ufffd"
	must(t, os.WriteFile("source/"+name, []byte("selected"), 0600))
	invoke(t, "run", "tree", "-c", "child.yaml")
	rejected(t, "download", "web/tree@latest", "--path", "/caf\xe9", "--into", "out.tar")
	if _, err := os.Stat("out.tar"); !os.IsNotExist(err) {
		t.Fatalf("invalid selector left an archive, stat error = %v", err)
	}
	invoke(t, "download", "web/tree@latest", "--path", "/"+name, "--into", "out.tar")
	f, err := os.Open("out.tar")
	must(t, err)
	defer f.Close()
	h, err := tar.NewReader(f).Next()
	must(t, err)
	if h.Name != name {
		t.Fatalf("got %q, want %q", h.Name, name)
	}
}
