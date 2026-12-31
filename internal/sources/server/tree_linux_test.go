package server

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestRawUnixPaths(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	ok(t, os.Mkdir(src+"/d\x80", 0700))
	const file = "/d\x80/node\xfe"
	ok(t, os.WriteFile(src+file, []byte("contents"), 0600))
	ok(t, os.Link(src+file, src+"/z\xff"))
	req, err := json.Marshal(request{Version: 1, Root: src})
	ok(t, err)
	var stream bytes.Buffer
	ok(t, Read(t.Context(), bytes.NewReader(req), &stream))
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return receive(&stream, s) }))
	got, err := os.ReadFile(dest + file)
	ok(t, err)
	original, err := os.Stat(dest + file)
	ok(t, err)
	alias, err := os.Stat(dest + "/z\xff")
	ok(t, err)
	if string(got) != "contents" || !os.SameFile(original, alias) {
		t.Fatal("raw byte paths did not round trip")
	}
}
