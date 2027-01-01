package server

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestResourceForkRestore(t *testing.T) {
	for _, route := range []string{"local", "ssh"} {
		t.Run(route, func(t *testing.T) {
			src, dest := t.TempDir(), t.TempDir()+"/restore"
			const attr = "com.apple.ResourceFork"
			want := bytes.Repeat([]byte{0, 1, 255, 127}, 1<<20)
			ok(t, os.WriteFile(src+"/file", []byte("x"), 0600))
			ok(t, unix.Lsetxattr(src+"/file", attr, want, 0))
			ok(t, Restore(t.Context(), dest, func(s Sink) error {
				if route == "local" {
					return Capture(t.Context(), config.Server{Root: src}, s)
				}
				req, err := json.Marshal(request{Version: 1, Root: src})
				ok(t, err)
				var wire bytes.Buffer
				if err := Read(t.Context(), bytes.NewReader(req), &wire); err != nil {
					return err
				}
				return receiveTree(&wire, nil, s)
			}))
			data, err := os.ReadFile(dest + "/file")
			ok(t, err)
			got, err := attrs(dest + "/file")
			ok(t, err)
			if string(data) != "x" || !bytes.Equal(got[attr], want) {
				t.Fatalf("restored data %q with %d resource bytes", data, len(got[attr]))
			}
		})
	}
}
