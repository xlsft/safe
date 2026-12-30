package engine

import (
	"github.com/xlsft/safe/config"
	"os"
	"testing"
)

func TestBudget(t *testing.T) {
	c := new(config.Config)
	d := t.TempDir()
	c.Runtime.State = d + "/state"
	c.Runtime.Cache = d + "/cache"
	c.Defaults()
	c.Limits.Disk.Max = "1MiB"
	c.Limits.Disk.Reserve = "1MiB"
	path := c.Runtime.State + "/journal"
	if e := writeState(c, path, []byte("current"), true); e != nil {
		t.Fatal(e)
	}
	if writeState(c, path, make([]byte, 2<<20), false) == nil {
		t.Fatal("exceeded cap")
	}
	c.Limits.Disk.Reserve = "100000000GiB"
	if writeState(c, path, []byte("new"), false) == nil {
		t.Fatal("consumed reserve")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "current" {
		t.Fatal("journal lost")
	}
}
