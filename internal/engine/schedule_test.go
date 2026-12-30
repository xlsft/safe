package engine

import (
	"github.com/xlsft/safe/config"
	"testing"
	"time"
)

func TestIntervalAnchor(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State = t.TempDir()
	c.Runtime.Cache = t.TempDir()
	start := time.Date(2026, 2, 1, 1, 2, 3, 0, time.UTC)
	s := config.Schedule{Every: "6h"}
	job, e := loadTick(c, "run-test", s, start)
	if e != nil {
		t.Fatal(e)
	}
	job.Due = job.Next
	id := job.id()
	if e = job.save(c); e != nil {
		t.Fatal(e)
	}
	later := start.Add(31 * time.Hour)
	job, e = loadTick(c, "run-test", s, later)
	if e != nil || job.id() != id {
		t.Fatal("lost journal")
	}
	if e = job.advance(s, later); e != nil || !job.Next.Equal(start.Add(36*time.Hour)) {
		t.Fatal(job.Next, e)
	}
}
