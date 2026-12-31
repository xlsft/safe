package schedule

import (
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestAutumnClockChange(t *testing.T) {
	zone, e := time.LoadLocation("America/New_York")
	if e != nil {
		t.Fatal(e)
	}
	// 01:30 occurs twice. Skip the second occurrence even across a restart.
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC).In(zone)
	job := Tick{Due: first}
	if e = job.Advance(config.Schedule{Cron: "30 1 * * *"}, first); e != nil {
		t.Fatal(e)
	}
	if !job.Next.Equal(first.Add(25 * time.Hour)) {
		t.Fatal(job.Next)
	}
}

func TestInvalidJournalsAndSchedules(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State = t.TempDir()
	c.Runtime.Cache = t.TempDir()
	now := time.Now()
	bad := config.Schedule{Cron: "broken"}
	if _, e := Load(c, "test", bad, now); e == nil {
		t.Fatal("invalid cron accepted")
	}
	job := Tick{Key: "test", Due: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if job.Save(c) == nil {
		t.Fatal("unserializable occurrence persisted")
	}
	if job.Advance(config.Schedule{Every: "0s"}, now) == nil {
		t.Fatal("zero interval")
	}
	if e := os.MkdirAll(c.Runtime.State+"/ticks/test.json", 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := Load(c, "test", config.Schedule{Every: "1h"}, now); e == nil {
		t.Fatal("unreadable journal reset")
	}
}

func TestAutumnClockChangeMultipleMinutes(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State = t.TempDir()
	c.Runtime.Cache = t.TempDir()
	c.Runtime.Timezone = "America/New_York"
	zone, err := time.LoadLocation(c.Runtime.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	rule := config.Schedule{Cron: "0,30 1 * * *"}
	first := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(zone)
	job, err := Load(c, "run-web", rule, first.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, due := range []time.Time{first, first.Add(30 * time.Minute)} {
		if !job.Next.Equal(due) {
			t.Fatal(job.Next)
		}
		job.Due = job.Next
		if err = job.Save(c); err != nil {
			t.Fatal(err)
		}
		job, err = Load(c, "run-web", rule, due)
		if err != nil {
			t.Fatal(err)
		}
		if err = job.Advance(rule, due); err != nil {
			t.Fatal(err)
		}
	}
	if !job.Next.Equal(first.Add(25 * time.Hour)) {
		t.Fatal(job.Next)
	}
}
