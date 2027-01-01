package main

import (
	"archive/tar"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/xlsft/safe/internal/engine"
)

func TestDownloadSkippedLinks(t *testing.T) {
	setupNetworkCommands(t)
	must(t, os.Mkdir("source/docs", 0700))
	must(t, os.WriteFile("source/a", []byte("outside"), 0600))
	must(t, os.Link("source/a", "source/docs/file"))
	must(t, os.Symlink("a", "source/outside"))
	must(t, os.WriteFile("source/docs/other", []byte("other"), 0600))
	invoke(t, "run", "tree", "-c", "child.yaml")

	out := invoke(t, "download", "web/tree@latest", "--path", "/docs", "--into", "download.tar")
	file, err := os.Open("download.tar")
	must(t, err)
	defer file.Close()
	r := tar.NewReader(file)
	header, err := r.Next()
	must(t, err)
	data, err := io.ReadAll(r)
	must(t, err)
	if header.Name != "docs/other" || string(data) != "other" {
		t.Fatalf("unexpected archive item: %q, %q", header.Name, data)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("unexpected extra entry: %v", err)
	}
	var result struct{ Omitted engine.Omissions }
	must(t, json.Unmarshal(out, &result))
	if result.Omitted != (engine.Omissions{Hardlinks: 1}) {
		t.Fatalf("incorrect omissions: %+v", result.Omitted)
	}
	if out := invoke(t, "download", "web/tree@latest", "--path", "/docs/other", "--into", "one.tar"); len(out) != 0 {
		t.Fatalf("reported unselected omissions: %q", out)
	}
}
