package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestReloadRepositoryBlock(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	next := a.Config()
	store := next.Stores["archive"]
	for _, size := range []string{"8Mi", "", "0MiB", "3MiB", "8MiB/s", "128MiB", "1GiB"} {
		store.Repository.Block = size
		next.Stores["archive"] = store
		err = a.Reload(t.Context(), next)
		if err == nil || !strings.Contains(err.Error(), "stores.archive.repository.block") {
			t.Errorf("block %q: %v", size, err)
		}
	}
	if got := a.Config().Stores["archive"].Repository.Block; got != "8MiB" {
		t.Fatalf("default block changed to %q", got)
	}
	for _, size := range []string{"1MiB", "2MiB", "4MiB", "8MiB", "16MiB", "32MiB", "64MiB"} {
		store.Repository.Block = size
		next.Stores["archive"] = store
		must(t, a.Reload(t.Context(), next))
	}
}

func TestReloadExclusiveSourceInput(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	next := a.Config()
	web := next.Sources["web"]
	web.S3 = next.Sources["uploads"].S3
	next.Sources["web"] = web
	err = a.Reload(t.Context(), next)
	if err == nil || !strings.Contains(err.Error(), "sources.web") {
		t.Errorf("accepted server and S3 or returned unrelated error: %v", err)
	}
	if got := a.Config().Sources["web"]; got.Server == nil || got.S3 != nil {
		t.Fatal("ambiguous input replaced the active server")
	}
	web.Server = nil
	next.Sources["web"] = web
	must(t, a.Reload(t.Context(), next))
	if got := a.Config().Sources["web"]; got.Server != nil || got.S3 == nil {
		t.Fatal("valid switch to S3 did not take effect")
	}
}

func TestReloadPositiveScheduleIntervals(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	c.Recovery = nil
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()

	for _, every := range []string{"0m", "-1h", "invalid"} {
		next := a.Config()
		web := next.Sources["web"]
		web.Schedule = config.Schedule{Every: every}
		next.Sources["web"] = web
		err = a.Reload(t.Context(), next)
		if err == nil || !strings.Contains(err.Error(), "sources.web.schedule") {
			t.Errorf("source interval %q: %v", every, err)
		}

		next = a.Config()
		next.Stores["archive"].Verify.Schedule = config.Schedule{Every: every}
		err = a.Reload(t.Context(), next)
		if err == nil || !strings.Contains(err.Error(), "stores.archive.verify.schedule") {
			t.Errorf("verification interval %q: %v", every, err)
		}
	}
	active := a.Config()
	if active.Sources["web"].Schedule != c.Sources["web"].Schedule ||
		active.Stores["archive"].Verify.Schedule != c.Stores["archive"].Verify.Schedule {
		t.Fatal("invalid interval replaced an active schedule")
	}
}
