package server

import (
	"bytes"
	"encoding/json"
	repo "github.com/xlsft/safe/internal/repository"
	"io"
	"os"
	"testing"
)

func TestRemoteTree(t *testing.T) {
	d := t.TempDir()
	ctx := t.Context()
	if e := os.Mkdir(d+"/a", 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(d+"/a/data", []byte("good"), 0600); e != nil {
		t.Fatal(e)
	}
	os.Link(d+"/a/data", d+"/hard")
	os.Symlink("a/data", d+"/sym")
	os.WriteFile(d+"/skip", []byte("secret"), 0600)
	b, _ := json.Marshal(request{1, d, nil, []string{"/skip"}})
	var buf bytes.Buffer
	if e := Read(ctx, bytes.NewReader(b), &buf); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(buf.Bytes(), []byte("secret")) {
		t.Fatal("excluded file")
	}
	raw := buf.Bytes()
	if e := receive(bytes.NewReader(raw[:len(raw)-1]), func(_ repo.Entry, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }); e == nil {
		t.Fatal("truncation accepted")
	}
	dest := t.TempDir() + "/restore"
	if e := Restore(ctx, dest, func(s Sink) error { return receive(&buf, s) }); e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile(dest + "/sym")
	if e != nil || string(got) != "good" {
		t.Fatal(e)
	}
	x, _ := os.Stat(dest + "/hard")
	y, _ := os.Stat(dest + "/a/data")
	if !os.SameFile(x, y) {
		t.Fatal("lost link")
	}
}

func TestUnixPathValidation(t *testing.T) {
	for _, name := range []string{".", "a", "a/\xff", "x\xfe/\x80", `a\b`} {
		if !validTreePath(name) {
			t.Errorf("rejected %q", name)
		}
	}
	for _, name := range []string{"", "/", "/\xff", "..", "../\xff", "a/../x", "x/.", "./name", "a//b", "a/", "a\x00b"} {
		if validTreePath(name) {
			t.Errorf("accepted %q", name)
		}
	}
}
