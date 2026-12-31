package state

import (
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestReclaimOnlyStaleRegularScratch(t *testing.T) {
	d := t.TempDir()
	c := &config.Config{}
	c.Runtime.State = d
	c.Runtime.Cache = d + "/cache"
	c.Defaults()
	scratch := d + "/.safe-scratch"
	if e := Write(c, d+"/ticks/test.json", nil, false); e != nil {
		t.Fatal(e)
	}
	old := time.Now().Add(-48 * time.Hour)
	stale := []string{d + "/.safe-secrets", d + "/ticks/.safe-12345", d + "/.safe-987", scratch + "/write-other", scratch + "/write-42"}
	for _, path := range stale {
		if e := os.WriteFile(path, []byte("keep"), 0600); e != nil {
			t.Fatal(e)
		}
		if e := os.Chtimes(path, old, old); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(scratch+"/write-1", nil, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(stale[0], scratch+"/write-2"); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(stale[4], d+"/alias"); e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{stale[4], d + "/alias", d + "/.safe-secrets"} {
		c.Keychain.File = key
		if e := Reclaim(c); e != nil {
			t.Fatal(e)
		}
		if b, e := os.ReadFile(key); e != nil || string(b) != "keep" {
			t.Fatal("lost keychain", key, e)
		}
	}
	if _, e := os.Stat(stale[4]); !os.IsNotExist(e) {
		t.Fatal("stale write survived", e)
	}
	for _, path := range append(stale[:4], scratch+"/write-1", scratch+"/write-2") {
		if _, e := os.Lstat(path); e != nil {
			t.Fatal(e)
		}
	}
}

func TestScratchRejectsSymlinkAndInvalidDestinations(t *testing.T) {
	d := t.TempDir()
	c := &config.Config{}
	c.Runtime.State = d
	c.Runtime.Cache = d + "/cache"
	c.Defaults()
	if e := os.Symlink(t.TempDir(), d+"/.safe-scratch"); e != nil {
		t.Fatal(e)
	}
	if Reclaim(c) == nil || Write(c, d+"/test", nil, true) == nil {
		t.Fatal("followed scratch symlink")
	}
	if e := os.Remove(d + "/.safe-scratch"); e != nil {
		t.Fatal(e)
	}
	if e := Write(c, d+"/file", nil, true); e != nil {
		t.Fatal(e)
	}
	if Write(c, d+"/file/data", nil, false) == nil {
		t.Fatal("wrote through a file")
	}
}

func TestStateWriteBoundaries(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	d := t.TempDir()
	c.Runtime.State = d + "/state"
	c.Runtime.Cache = d + "/cache"
	if Write(c, d+"/state/../escape", nil, true) == nil {
		t.Fatal("path escaped state")
	}
	if e := os.WriteFile(c.Runtime.State, nil, 0600); e != nil {
		t.Fatal(e)
	}
	check := func() {
		t.Helper()
		if Write(c, c.Runtime.State+"/data", nil, true) == nil {
			t.Fatal("write succeeded without scratch lock")
		}
		if release, e := Lock(c.Runtime.State, "scratch", true); e == nil {
			release()
			t.Fatal("invalid lock path")
		}
	}
	check()
	c.Runtime.State = d + "/other"
	if e := os.MkdirAll(c.Runtime.State+"/scratch.lock", 0700); e != nil {
		t.Fatal(e)
	}
	check()
}

func TestMissingFilesystem(t *testing.T) {
	if checkSpace(t.TempDir()+"/missing", config.Limits{}, 0) == nil {
		t.Fatal("unavailable filesystem reported space")
	}
}
