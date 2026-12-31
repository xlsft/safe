package engine

import (
	"os"
	"reflect"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestConfigSnapshotsIsolateHooksAndRetention(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	reject(t, a.Reload(t.Context(), nil))
	c.Sources["web"].Server.Hooks.Before = []string{"/usr/bin/false"}
	c.Sources["uploads"].Keep["daily"] = 1
	reject(t, a.Reload(t.Context(), c))
	check := func(days int) {
		t.Helper()
		current := a.Config()
		if hooks(current.Sources["web"]) || current.Sources["uploads"].Keep["daily"] != days {
			t.Fatal("external edit changed active hooks or retention")
		}
	}
	check(30)
	next := a.Config()
	next.Sources["uploads"].Keep["daily"] = 7
	check(30)
	must(t, a.Reload(t.Context(), next))
	next.Sources["web"].Server.Hooks.After = []string{"/usr/bin/false"}
	next.Sources["uploads"].Keep["daily"] = 0
	check(7)
}

func TestConfigSnapshotsPreserveRecoveryAndSeparateNestedFields(t *testing.T) {
	load := func() *config.Config {
		c, err := config.Load("../../examples/fleet/safe.yaml")
		must(t, err)
		return c
	}
	c := load()
	a, err := Open(t.Context(), c, Options{AllowHooks: true})
	must(t, err)
	defer a.Close()
	_, err = a.Config().RecoveryYAML()
	must(t, err)
	for _, edit := range []*config.Config{c, a.Config()} {
		edit.Recovery.To = ""
		edit.Metrics.Listen = ""
		edit.Share.Sources[0] = ""
		edit.Stores["archive"].Verify.Parts = 0
		*edit.Limits.Retries = 0
		*edit.Sources["gitlab"].Limits.Retries = 0
		edit.Sources["gitlab"].Server.Hooks.Before[0] = ""
		edit.Sources["gitlab"].Server.Hooks.After[0] = ""
		edit.Sources["proxy"].Server.Include[0] = ""
		edit.Sources["proxy"].Server.Exclude[0] = ""
		edit.Sources["uploads"].S3.Include[0] = ""
		edit.Sources["uploads"].S3.Exclude[0] = ""
		edit.Integrations["alerts"].Telegram.Chat = ""
		edit.Integrations["audit"].Webhook.URL = ""
		edit.Integrations["uptime"].Heartbeat.Every = ""
		edit.Integrations["audit"].Events[0] = ""
		delete(edit.Integrations, "alerts")
		delete(edit.Stores, "archive")
		delete(edit.Sources, "web")
		if !reflect.DeepEqual(a.Config(), load()) {
			t.Fatal("nested edit modified active config")
		}
	}
}

func TestConfigSnapshotsIsolateReceiverRoutes(t *testing.T) {
	c, err := config.Load("../../examples/network/vault.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	c.Node.Name = "other"
	c.Receive["archive"].Allow[0] = "other/system"
	delete(c.Receive, "archive")
	got := a.Config()
	if got.Node.Name != "vault" || got.Receive["archive"].Allow[0] != "gitlab/system" {
		t.Fatal("external edit changed receiver policy")
	}
}

func TestRejectedReloadCannotEnableHooks(t *testing.T) {
	f := newArchive(t)
	c := f.App.Config()
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	marker := f.dir + "/hook"
	c.Sources["web"].Server.Hooks.Before = []string{"/usr/bin/touch", marker}
	reject(t, a.Reload(t.Context(), c))
	_, err = a.Run(t.Context(), "web")
	must(t, err)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("hook from rejected configuration executed", err)
	}
}
