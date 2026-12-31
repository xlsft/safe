package engine

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func hookConfig(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	s := c.Sources["web"]
	s.Server = &config.Server{Local: true, Root: t.TempDir()}
	c.Sources["web"] = s
	return c
}

func TestHookPreflight(t *testing.T) {
	for _, tc := range []string{"missing after", "non-executable after", "missing before", "relative after"} {
		t.Run(tc, func(t *testing.T) {
			c := hookConfig(t)
			s := c.Sources["web"]
			marker := t.TempDir() + "/ran"
			unavailable := t.TempDir() + "/hook"
			s.Server.Hooks.Before = []string{"/usr/bin/touch", marker}
			s.Server.Hooks.After = []string{unavailable}
			switch tc {
			case "non-executable after":
				must(t, os.WriteFile(unavailable, []byte("#!/bin/sh\n"), 0600))
			case "missing before":
				s.Server.Hooks.Before, s.Server.Hooks.After = s.Server.Hooks.After, s.Server.Hooks.Before
			case "relative after":
				s.Server.Hooks.After = []string{"true"}
			}
			a := &App{opts: Options{AllowHooks: true}}
			err := a.capture(t.Context(), c, "web", s, func(repo.Entry, io.Reader) error { return nil })
			if err == nil || errors.Is(err, errCleanup) {
				t.Fatalf("expected preflight error, got %v", err)
			}
			for _, path := range []string{marker, c.Runtime.State + "/cleanup-web.json"} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("unexpected side effect at %s: %v", path, err)
				}
			}
		})
	}
}

func TestHookDisappearsAfterPreflight(t *testing.T) {
	c := hookConfig(t)
	s := c.Sources["web"]
	path := t.TempDir() + "/resume"
	install := func() { must(t, os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700)) }
	install()
	s.Server.Hooks.Before = []string{"/bin/rm", path}
	s.Server.Hooks.After = []string{path}
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	err = a.capture(t.Context(), c, "web", s, func(repo.Entry, io.Reader) error { return nil })
	if !errors.Is(err, errCleanup) {
		t.Fatal(err)
	}
	journal := c.Runtime.State + "/cleanup-web.json"
	_, err = os.Stat(journal)
	must(t, err)
	install()
	must(t, a.Cleanup(t.Context(), "web"))
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatal("journal remained after retry", err)
	}
}
