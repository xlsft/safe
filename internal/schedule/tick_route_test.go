package schedule

import (
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestTickDestinationIdentity(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	s := config.Source{To: "archive"}
	c.Sources = map[string]config.Source{"web": s}
	c.Stores = map[string]config.Store{"archive": {S3: config.S3{Bucket: "old"}}}
	job := Tick{Key: "run-web", Due: time.Now()}
	if source, ok := job.Source(c); !ok || source.To != "archive" {
		t.Fatal("legacy journal", source, ok)
	}
	if err := job.Save(c); err != nil {
		t.Fatal(err)
	}
	c.Stores["archive"] = config.Store{S3: config.S3{Bucket: "new"}}
	if _, ok := job.Source(c); ok {
		t.Fatal("reused store name accepted")
	}
	delete(c.Stores, "archive")
	if _, ok := job.Source(c); ok {
		t.Fatal("removed store accepted")
	}
	job.Due = time.Time{}
	if err := job.Save(c); err != nil {
		t.Fatal(err)
	}
	c.Node = &config.Node{Name: "sender", Network: "team", Parent: "vault"}
	c.Sources["web"] = config.Source{Parent: "target"}
	job.Due = time.Now()
	if err := job.Save(c); err != nil {
		t.Fatal(err)
	}
	c.Sources["web"] = config.Source{Parent: "changed"}
	if source, ok := job.Source(c); !ok || source.Parent != "target" || source.To != "" {
		t.Fatal("expected the new occurrence to remember its own route", source, ok)
	}
}
