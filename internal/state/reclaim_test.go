package state

import (
	"github.com/xlsft/safe/config"
	"os"
	"testing"
	"time"
)

func TestReclaimOnlyStaleRegularScratch(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	d := t.TempDir()
	c.Runtime.State = d
	if e := os.Mkdir(d+"/ticks", 0700); e != nil {
		t.Fatal(e)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"/.safe-new", "/.safe-old", "/ticks/.safe-old", "/journal"} {
		if e := os.WriteFile(d+name, nil, 0600); e != nil {
			t.Fatal(e)
		}
		if name != "/.safe-new" {
			if e := os.Chtimes(d+name, old, old); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e := os.Symlink(d+"/journal", d+"/.safe-link"); e != nil {
		t.Fatal(e)
	}
	if e := Reclaim(c); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"/.safe-old", "/ticks/.safe-old"} {
		if _, e := os.Stat(d + name); !os.IsNotExist(e) {
			t.Fatal(name, e)
		}
	}
	for _, name := range []string{"/.safe-new", "/.safe-link", "/journal"} {
		if _, e := os.Lstat(d + name); e != nil {
			t.Fatal(e)
		}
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
