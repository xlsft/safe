package schedule

import (
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestSchedulerDSTCoalesced(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	rule := config.Schedule{Cron: "0,30 1 * * *"}
	first := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(zone)
	tomorrow := first.Add(25 * time.Hour)
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    time.Time
	}{
		{"before second minute", 29 * time.Minute, first.Add(30 * time.Minute)},
		{"exactly second minute", 30 * time.Minute, tomorrow},
		{"before rollback", 50 * time.Minute, tomorrow},
		{"at rollback", time.Hour, tomorrow},
		{"after rollback", 70 * time.Minute, tomorrow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Simulate a persisted Due with no transition data.
			job := Tick{Due: first.UTC(), Next: first.UTC()}
			covered := first.Add(tc.elapsed)
			if err := job.Advance(rule, covered); err != nil {
				t.Fatal(err)
			}
			if !job.Next.Equal(tc.want) {
				t.Fatalf("covered through %v, got %v, want %v", covered, job.Next, tc.want)
			}
		})
	}
}

func TestCronFreshDuringFold(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Runtime.Timezone = "America/New_York"
	zone, err := time.LoadLocation(c.Runtime.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	rule := config.Schedule{Cron: "0,30 1 * * *"}
	second := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(zone)
	// A new schedule hasn't covered either minute of the repeated hour.
	job, err := Load(c, "run-web", rule, second.Add(-10*time.Minute))
	if err != nil || !job.Next.Equal(second) {
		t.Fatal(job, err)
	}
	job.Due = job.Next
	if err := job.Advance(rule, second.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !job.Next.Equal(second.Add(30 * time.Minute)) {
		t.Fatal(job.Next)
	}
}

func TestCronManualCoverageAcrossFold(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(zone)
	job := Tick{Next: first}
	covered := first.Add(70 * time.Minute)
	if err := job.Advance(config.Schedule{Cron: "broken"}, covered); err == nil ||
		!job.Next.Equal(first) {
		t.Fatal("invalid schedule changed the occurrence or returned no error", job.Next)
	}
	if err := job.Advance(config.Schedule{Cron: "0,30 1 * * *"}, covered); err != nil {
		t.Fatal(err)
	}
	if !job.Next.Equal(first.Add(25 * time.Hour)) {
		t.Fatal(job.Next)
	}
}
