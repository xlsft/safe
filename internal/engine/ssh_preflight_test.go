package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
)

func TestHost2SSHPreflight(t *testing.T) {
	c := hookConfig(t)
	s := c.Sources["web"]
	s.Server.Local, s.Server.Host = false, "backup@127.0.0.1"
	a := &App{opts: Options{AllowHooks: true}}

	// Replay a local tree for safe read and use a local shell for SSH commands.
	d := t.TempDir()
	var stream bytes.Buffer
	req := fmt.Sprintf(`{"Version":1,"Root":%q}`, s.Server.Root)
	must(t, server.Read(t.Context(), strings.NewReader(req), &stream))
	must(t, os.WriteFile(d+"/ssh.stream", stream.Bytes(), 0600))
	must(t, os.WriteFile(d+"/ssh", []byte(`#!/bin/sh
for last do :; done
if [ "$last" = 'safe read' ]; then cat >/dev/null; cat "$0.stream"; exit; fi
exec /bin/sh -c "$last"
`), 0700))
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))

	for _, tc := range []string{
		"missing after", "non-executable", "directory", "missing before", "valid",
	} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			c.Runtime.State = t.TempDir()
			path := dir + "/host's resume"
			marker := dir + "/down"
			s.Server.Hooks.Before = []string{"/usr/bin/touch", marker}
			s.Server.Hooks.After = []string{path, marker}
			switch tc {
			case "non-executable":
				must(t, os.WriteFile(path, []byte("#!/bin/sh\n"), 0600))
			case "directory":
				must(t, os.Mkdir(path, 0700))
			case "missing before":
				s.Server.Hooks.Before, s.Server.Hooks.After = s.Server.Hooks.After, s.Server.Hooks.Before
			case "valid":
				must(t, os.WriteFile(path, []byte("#!/bin/sh\nmv \"$1\" \"$1.up\"\n"), 0700))
			}
			captured := false
			err := a.capture(t.Context(), c, "web", s, func(repo.Entry, io.Reader) error {
				captured = true
				return nil
			})
			if tc == "valid" {
				must(t, err)
				_, err = os.Stat(marker + ".up")
				must(t, err)
				if !captured {
					t.Fatal("missing capture")
				}
			} else if err == nil || errors.Is(err, errCleanup) || captured {
				t.Errorf("expected preflight failure, captured=%t, err=%v", captured, err)
			}
			for _, file := range []string{marker, c.Runtime.State + "/cleanup-web.json"} {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Errorf("unexpected side effect at %s: %v", file, err)
				}
			}
		})
	}
}
