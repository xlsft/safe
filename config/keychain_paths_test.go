package config

import (
	"os"
	"testing"
)

func TestKeychainPathAliases(t *testing.T) {
	d := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Mkdir(d+"/state", 0700))
	check(os.Symlink(d+"/state", d+"/alias"))
	check(os.Symlink(d, d+"/base"))
	check(os.WriteFile(d+"/state/key", []byte("private"), 0600))
	check(os.Symlink(d+"/state/key", d+"/link"))
	check(os.Symlink(d+"/loop", d+"/loop"))
	check(os.Symlink(d+"/state/missing", d+"/dangling"))
	check(os.WriteFile(d+"/bundle", []byte("sealed"), 0600))
	check(os.Link(d+"/bundle", d+"/hardlink"))

	var c Config
	c.Runtime.State, c.Runtime.Cache = d+"/state", d+"/cache"
	c.Keychain.File = d + "/bundle"
	c.Defaults()
	for _, name := range []string{
		"/alias/new", "/alias/nested/new", "/base/cache/new", "/link",
		"/base/bundle", "/hardlink", "/loop", "/dangling",
	} {
		c.Keychain.Identity = d + name
		if err := c.Validate(); err == nil {
			t.Errorf("accepted identity %s", name)
		}
	}
	c.Runtime.State = d + "/alias"
	c.Keychain.Identity = d + "/state/new"
	if err := c.Validate(); err == nil {
		t.Error("accepted identity under aliased runtime.state")
	}
	c.Keychain.Identity = d + "/base/private/new"
	check(c.Validate())
	c.Keychain.File = d + "/loop"
	if err := c.Validate(); err == nil {
		t.Error("accepted unresolved bundle")
	}
	c.Keychain.File = d + "/bundle"
	c.Runtime.Cache = d + "/loop"
	if err := c.Validate(); err == nil {
		t.Error("accepted unresolved cache")
	}
}
