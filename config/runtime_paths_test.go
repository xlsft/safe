package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestRuntimeDirectoryAliases(t *testing.T) {
	d := t.TempDir()
	if err := os.Mkdir(d+"/state", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("state", d+"/alias"); err != nil {
		t.Fatal(err)
	}
	// Exercise the directory identity fallback even on case-sensitive
	// filesystems without a bind mount.
	if !insidePhysical(d+"/alias/child", d+"/state") {
		t.Fatal("missed an aliased parent directory")
	}
	file := d + "/safe.yaml"
	for _, pair := range [][2]string{
		{"state", "alias"},
		{"state", "alias/cache"},
		{"alias/new/state", "state/new"},
	} {
		plan := fmt.Sprintf("node: {name: test}\nruntime: {state: %q, cache: %q}\n", d+"/"+pair[0], d+"/"+pair[1])
		if err := os.WriteFile(file, []byte(plan), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(file); err == nil || !strings.Contains(err.Error(), "overlapping state and cache") {
			t.Errorf("state %q, cache %q: %v", pair[0], pair[1], err)
		}
	}
	var c Config
	c.Runtime.State, c.Runtime.Cache = d+"/alias/new", d+"/state/new-cache"
	c.Defaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Runtime.Cache = d + "/state/new"
	if err := c.Validate(); err == nil {
		t.Fatal("accepted aliases of the same missing directory")
	}
}
