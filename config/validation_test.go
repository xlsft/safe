package config

import (
	"os"
	"strings"
	"testing"
)

func TestInvalidFleetSettings(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"relative path":       func(c *Config) { c.Runtime.State = "state" },
		"overlap":             func(c *Config) { c.Runtime.Cache = c.Runtime.State + "/cache" },
		"unlock inside state": func(c *Config) { c.Keychain.Identity = c.Runtime.State + "/key" },
		"size overflow":       func(c *Config) { c.Limits.Disk.Max = "999999999999999TB" },
		"duration":            func(c *Config) { c.Limits.Timeout = "tomorrow" },
		"origin":              func(c *Config) { c.Share.URL = "http://example.org" },
		"port":                func(c *Config) { c.Share.URL = "https://example.org:65536" },
		"sharing":             func(c *Config) { c.Share.Sources = []string{"missing"} },
		"recovery":            func(c *Config) { c.Recovery.To = "elsewhere" },
		"webhook":             func(c *Config) { c.Integrations["audit"].Webhook.URL = "https://user@example.org" },
		"heartbeat":           func(c *Config) { c.Integrations["uptime"].Heartbeat.Every = "never" },
		"impossible date":     func(c *Config) { c.Stores["archive"].Verify.Schedule = Schedule{Cron: "0 0 31 2 *"} },
		"duplicate store":     func(c *Config) { c.Stores["duplicate"] = c.Stores["archive"] },
		"invalid limit":       func(c *Config) { s := c.Sources["web"]; s.Guard.MinSize = "unknown"; c.Sources["web"] = s },
		"glob":                func(c *Config) { c.Sources["web"].Server.Include = []string{"/var/*"} },
		"excluded tree":       func(c *Config) { c.Sources["proxy"].Server.Exclude = []string{"/etc"} },
		"excluded prefixes":   func(c *Config) { c.Sources["uploads"].S3.Exclude = []string{"media/", "docs/"} },
		"missing source type": func(c *Config) { s := c.Sources["web"]; s.Server = nil; c.Sources["web"] = s },
	} {
		t.Run(name, func(t *testing.T) {
			c, e := Load("../examples/fleet/safe.yaml")
			if e != nil {
				t.Fatal(e)
			}
			change(c)
			if c.Validate() == nil {
				t.Fatal("invalid plan accepted")
			}
		})
	}
	if (S3{Prefix: "a/"}).Select("b/secret") {
		t.Fatal("selected outside prefix")
	}
}

func TestIncludeErrors(t *testing.T) {
	d := t.TempDir()
	base, e := os.ReadFile("../safe.yaml")
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ root, child, reason string }{
		{strings.Split(string(base), "sources:")[0], "", "missing stores"},
		{"---\n{}\n---\n{}", "", "one document"},
		{"node: {name: web}\ntypo: true", "", "root.yaml:2:1: typo: unknown key"},
		{"include: [child.yaml]", "sources:\n  web:\n    server: {local: true}\n    to: archive\n    schedule: {every: 1h}\n    typo: true", "child.yaml:6:5: sources.web.typo: unknown key"},
		{"include: [null]", "", "null"},
		{"include: [missing.yaml]", "", "unmatched include"},
		{"include: [child.yaml]\n" + string(base), string(base), "duplicate"},
		{"include: [child.yaml]", "runtime: {timezone: UTC}\n" + string(base), "root-only"},
		{"runtime: {cache: /var/lib/safe}\n" + string(base), "", "overlapping"},
		{"share: {url: https://example.org, ttl: 1h, sources: [missing]}\n" + string(base), "", "unknown source"},
	} {
		for name, data := range map[string]string{"root.yaml": tc.root, "child.yaml": tc.child} {
			if e = os.WriteFile(d+"/"+name, []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
		}
		if _, e = Load(d + "/root.yaml"); e == nil || !strings.Contains(e.Error(), tc.reason) {
			t.Errorf("want %s, got %v", tc.reason, e)
		}
	}
}

func TestDamagedEmbeddedSchema(t *testing.T) {
	original := schema
	defer func() { schema = original }()
	for _, broken := range []string{"{", `{"type":"string","pattern":"["}`} {
		schema = []byte(broken)
		if _, e := Load("../safe.yaml"); e == nil || strings.Contains(e.Error(), "invalid value") {
			t.Fatal("compiled damaged schema", e)
		}
	}
}
