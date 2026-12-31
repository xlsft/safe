package engine

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestJournalRequiresIdenticalCleanupArguments(t *testing.T) {
	cfg, e := config.Load("../../safe.yaml")
	must(t, e)
	cfg.Runtime.State = t.TempDir()
	s := cfg.Sources["web"]
	s.Server = &config.Server{Local: true, Root: t.TempDir()}
	s.Server.Hooks.After = []string{"/usr/bin/true", "db 1"}
	old, e := json.Marshal(s.Server)
	must(t, e)
	path := cfg.Runtime.State + "/cleanup-web.json"
	must(t, os.WriteFile(path, old, 0600))
	s.Server.Hooks.After = []string{"/usr/bin/true", "db", "1"}
	cfg.Sources["web"] = s
	a, e := Open(t.Context(), cfg, Options{AllowHooks: true})
	must(t, e)
	defer a.Close()
	reject(t, a.Cleanup(t.Context(), "web"))
	b, e := os.ReadFile(path)
	must(t, e)
	if string(b) != string(old) {
		t.Fatal("cleanup journal was changed")
	}
}
