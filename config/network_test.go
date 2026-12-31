package config

import (
	"strings"
	"testing"
)

func TestNetworkPlans(t *testing.T) {
	child, e := Load("../examples/network/gitlab.yaml")
	if e != nil || child.Sources["system"].Parent != "archive" || !strings.Contains(string(child.YAML()), "parent: archive") {
		t.Fatal(child, e)
	}
	child.Node = nil
	if child.Validate() == nil {
		t.Error("unbound route")
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Node.Name = "gitlab" },
		func(c *Config) { c.Node.Listen = ":0" },
		func(c *Config) { c.Node.Network = "other" },
		func(c *Config) { c.Node = nil },
		func(c *Config) { delete(c.Stores, "archive") },
		func(c *Config) { c.Receive["other"] = c.Receive["archive"] },
		func(c *Config) { r := c.Receive["archive"]; r.Restore = "/"; c.Receive["archive"] = r },
	} {
		p, e := Load("../examples/network/vault.yaml")
		if e != nil {
			t.Fatal(e)
		}
		change(p)
		if p.Validate() == nil {
			t.Fatal("invalid route accepted")
		}
	}
}
