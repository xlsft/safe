package server

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"golang.org/x/sys/unix"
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

func TestLinuxBinaryAttributeRestore(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	const file = "/raw\xff"
	ok(t, os.WriteFile(src+file, []byte("sample"), 0600))
	want := map[string][]byte{"user.raw\xff": {0xff, 0, 0x80}, "user.raw\ufffd": {1}, "user.raw\xfe": {}}
	for name, value := range want {
		if e := unix.Lsetxattr(src+file, name, value, 0); e == unix.ENOTSUP {
			t.Skip("extended attributes unavailable")
		} else {
			ok(t, e)
		}
	}
	req, err := json.Marshal(request{Version: 1, Root: src})
	ok(t, err)
	var stream bytes.Buffer
	ok(t, Read(t.Context(), bytes.NewReader(req), &stream))
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return receive(&stream, s) }))
	got, err := attrs(dest + file)
	ok(t, err)
	for name, value := range want {
		if data, present := got[name]; !present || !bytes.Equal(data, value) {
			t.Errorf("restored %q, want %q", got, want)
		}
	}
}
