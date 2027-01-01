package engine

import (
	"reflect"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func setupReloadApp(t *testing.T) *App {
	t.Helper()
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Recovery = nil // Permit edits to the loaded plan without exporting stale YAML.
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	t.Cleanup(func() { a.Close() })
	return a
}

func rejectSetupEdit(t *testing.T, a *App, next *config.Config, path string) {
	t.Helper()
	before := a.Config()
	if err := a.Reload(t.Context(), next); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected reload error for %s, got %v", path, err)
	}
	if !reflect.DeepEqual(before, a.Config()) {
		t.Fatal("failed reload changed the active plan")
	}
}

func TestSetupLocalHost(t *testing.T) {
	a := setupReloadApp(t)
	for _, server := range []config.Server{
		{Local: true, Host: "backup"},
		{Local: true, User: "root"},
		{Local: true, Port: 2222},
		{Local: true, Identity: config.Secret{Key: "ssh"}},
		{},
		{Host: "root@backup", User: "root"},
	} {
		next := a.Config()
		server.Root = "/"
		*next.Sources["web"].Server = server
		rejectSetupEdit(t, a, next, "sources.web.server")
	}
	next := a.Config()
	*next.Sources["web"].Server = config.Server{Root: "/", Host: "db_alias", User: "backup"}
	must(t, a.Reload(t.Context(), next))
}

func TestSetupZeroTimeout(t *testing.T) {
	a := setupReloadApp(t)
	for _, timeout := range []string{"0m", "-1h", "invalid"} {
		next := a.Config()
		src := next.Sources["web"]
		src.Limits.Timeout = timeout
		next.Sources["web"] = src
		rejectSetupEdit(t, a, next, "sources.web.limits.timeout")

		next = a.Config()
		next.Limits.Timeout = timeout
		rejectSetupEdit(t, a, next, "limits.timeout")
	}
	next := a.Config()
	next.Limits.Timeout = "1h"
	src := next.Sources["web"]
	src.Limits.Timeout = ""
	next.Sources["web"] = src
	next.Defaults()
	must(t, a.Reload(t.Context(), next))
	if got := a.Config().Sources["web"].Limits.Timeout; got != "1h" {
		t.Fatalf("unexpected inherited timeout %q", got)
	}
}

func TestSetupParts(t *testing.T) {
	a := setupReloadApp(t)
	for _, parts := range []int{257, 0, -1} {
		next := a.Config()
		next.Stores["archive"].Verify.Parts = parts
		rejectSetupEdit(t, a, next, "stores.archive.verify.parts")
	}
	for _, parts := range []int{1, 256} {
		next := a.Config()
		next.Stores["archive"].Verify.Parts = parts
		must(t, a.Reload(t.Context(), next))
	}
}

func TestSetupRelativeExclude(t *testing.T) {
	a := setupReloadApp(t)
	for _, server := range []config.Server{
		{Root: "/", Exclude: []string{"tmp"}},
		{Root: "/", Include: []string{"etc"}},
		{Root: "tree"},
		{Root: "/", Exclude: []string{"/"}},
	} {
		next := a.Config()
		server.Local = true
		*next.Sources["web"].Server = server
		rejectSetupEdit(t, a, next, "sources.web.server")
	}
	next := a.Config()
	server := next.Sources["web"].Server
	server.Root = "/host"
	server.Include = []string{"/"}
	server.Exclude = []string{"/tmp"}
	must(t, a.Reload(t.Context(), next))
}

func TestSetupDeletion(t *testing.T) {
	a := setupReloadApp(t)
	withGuard := func(value string) *config.Config {
		next := a.Config()
		src := next.Sources["web"]
		src.Guard.MaxDeletion = value
		next.Sources["web"] = src
		return next
	}
	must(t, a.Reload(t.Context(), withGuard("10%")))
	for _, value := range []string{"110%", "101%", "-1%", "0.5%", "01%", "50", "%"} {
		rejectSetupEdit(t, a, withGuard(value), "sources.web.guard.max_deletion")
	}
	for _, value := range []string{"0%", "1%", "99%", "100%", ""} {
		must(t, a.Reload(t.Context(), withGuard(value)))
	}
}

func TestSetupCronAndEvery(t *testing.T) {
	a := setupReloadApp(t)
	for _, schedule := range []config.Schedule{
		{Cron: "0 2 * * *", Every: "1m"},
		{},
	} {
		next := a.Config()
		src := next.Sources["web"]
		src.Schedule = schedule
		next.Sources["web"] = src
		rejectSetupEdit(t, a, next, "sources.web.schedule")

		next = a.Config()
		next.Stores["archive"].Verify.Schedule = schedule
		rejectSetupEdit(t, a, next, "stores.archive.verify.schedule")
	}
	next := a.Config()
	src := next.Sources["web"]
	src.Schedule = config.Schedule{Every: "1m"}
	next.Sources["web"] = src
	next.Stores["archive"].Verify.Schedule = config.Schedule{Every: "1h"}
	must(t, a.Reload(t.Context(), next))
}
