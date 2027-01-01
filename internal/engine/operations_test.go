package engine

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestCleanupOnCaptureFailure(t *testing.T) {
	c, e := config.Load("../../safe.yaml")
	if e != nil {
		t.Fatal(e)
	}
	d := t.TempDir()
	c.Runtime.State = d + "/state"
	c.Runtime.Cache = d + "/cache"
	input := d + "/tree"
	if e = os.Mkdir(input, 0700); e != nil {
		t.Fatal(e)
	}
	marker := d + "/finished"
	source := c.Sources["web"]
	source.Server = &config.Server{Local: true, Root: input}
	source.Server.Hooks.After = []string{"/usr/bin/touch", marker}
	c.Sources["web"] = source
	if _, e = Open(t.Context(), c, Options{}); e == nil {
		t.Fatal("hooks require opt-in")
	}
	a, e := Open(t.Context(), c, Options{AllowHooks: true})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	sentinel := errors.New("partial")
	e = a.capture(t.Context(), c, "web", source, func(repo.Entry, io.Reader) error { return sentinel })
	if !errors.Is(e, sentinel) {
		t.Fatal(e)
	}
	if _, e = os.Stat(marker); e != nil {
		t.Fatal("missing cleanup", e)
	}
}
func TestQueueIsolationAndMetrics(t *testing.T) {
	c, e := config.Load("../../examples/fleet/safe.yaml")
	if e != nil {
		t.Fatal(e)
	}
	d := t.TempDir()
	c.Runtime.State = d + "/state"
	c.Runtime.Cache = d + "/cache"
	a, e := Open(t.Context(), c, Options{AllowHooks: true})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	a.emit(event.Event{Source: "web", Kind: "completed"})
	a.emit(event.Event{Source: "web", Kind: "failed"})
	for name, count := range map[string]int{"alerts": 1, "audit": 2, "uptime": 0} {
		files, e := filepath.Glob(filepath.Join(c.Runtime.State, "outbox", name, "*.json"))
		if e != nil || len(files) != count {
			t.Fatalf("%s: %v", name, files)
		}
	}
	a.metrics.run("web", repo.Snapshot{ID: "private", Completed: time.Now()}, nil, time.Now(), true)
	rr := httptest.NewRecorder()
	a.Metrics().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(rr.Body.String(), "private") || !strings.Contains(rr.Body.String(), "safe_backup_last_success_timestamp_seconds") {
		t.Fatal(rr.Body)
	}
	active := a.activeConfig()
	next := *c
	next.Runtime.State = "/other"
	if a.Reload(context.Background(), &next) == nil || a.activeConfig() != active {
		t.Fatal("reload mutated live config")
	}
}

func TestReloadKeepsGatewayLifecycleConsistent(t *testing.T) {
	c, e := config.Load("../../examples/fleet/safe.yaml")
	must(t, e)
	without := *c
	without.Share = nil
	for _, pair := range [][2]*config.Config{{c, &without}, {&without, c}} {
		a, e := Open(t.Context(), pair[0], Options{AllowHooks: true})
		must(t, e)
		active := a.activeConfig()
		reject(t, a.Reload(t.Context(), pair[1]))
		if a.activeConfig() != active {
			t.Fatal("activated a plan with an unavailable listener")
		}
		a.Close()
	}
}
