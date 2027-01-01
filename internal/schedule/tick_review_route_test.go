package schedule

import (
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestReviewRouteAcrossRevision(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Node = &config.Node{Name: "sender", Network: "team", Parent: "vault"}
	c.Sources = map[string]config.Source{"web": {Parent: "archive"}}
	now := time.Now().UTC()
	rule := config.Schedule{Every: "1h"}
	load := func() *Tick {
		t.Helper()
		job, err := Load(c, "run-web", rule, now)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	save := func(job *Tick) {
		t.Helper()
		if err := job.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	job := load()
	job.Due = job.Next
	save(job)
	job.ReviewRun, job.LastAttempt = job.ID(), job.ID()
	job.Alert, job.Missed = true, job.Due
	job.Next, job.Due = now.Add(time.Hour), time.Time{}
	// Reload while the original capture is still returning its hold.
	c.Sources["web"] = config.Source{Parent: "other"}
	save(job)
	job = load()
	if src, ok := job.Source(c); !ok || src.Parent != "archive" {
		t.Fatal("lost review route after restart", src, ok)
	}
	// A pending admission for the next occurrence has its own destination.
	job.Due = job.Next
	save(job)
	if src, ok := job.Source(c); !ok || src.Parent != "other" {
		t.Fatal("inherited the previous route", src, ok)
	}
	rule = config.Schedule{Every: "2h"}
	job = load()
	if src, ok := job.Source(c); !ok || src.Parent != "archive" {
		t.Fatal("lost review route after revision", src, ok)
	}
	c.Node.Parent = "replacement"
	if _, ok := job.Source(c); ok {
		t.Fatal("review redirected to a different node")
	}
	job.ReviewRun = ""
	save(job)
	if src, ok := load().Source(c); !ok || src.Parent != "other" {
		t.Fatal("retained route after review", src, ok)
	}
}
