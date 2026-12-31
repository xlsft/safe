package schedule

import (
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestTimezoneChangesOnlyCronRevision(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Runtime.Timezone = "UTC"
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	every := config.Schedule{Every: "6h"}
	tick, err := Load(c, "run-web", every, start)
	if err != nil {
		t.Fatal(err)
	}
	if err = tick.Advance(every, start); err != nil {
		t.Fatal(err)
	}
	if err = tick.Save(c); err != nil {
		t.Fatal(err)
	}
	cron := config.Schedule{Cron: "0 4 * * *"}
	first, err := Load(c, "verify-store", cron, start)
	if err != nil {
		t.Fatal(err)
	}
	c.Runtime.Timezone = "Asia/Tokyo"
	zone, err := time.LoadLocation(c.Runtime.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	now := start.Add(time.Hour).In(zone)
	tick, err = Load(c, "run-web", every, now)
	if err != nil || !tick.Next.Equal(start.Add(6*time.Hour)) || tick.Revision != "|6h|" {
		t.Fatal(tick, err)
	}
	next, err := Load(c, "verify-store", cron, now)
	if err != nil || next.Next.Equal(first.Next) || next.Next.Hour() != 4 {
		t.Fatal(next, err)
	}
	tick.Revision, tick.Due = "|6h|UTC", tick.Next
	if err = tick.Save(c); err != nil {
		t.Fatal(err)
	}
	legacy, err := Load(c, "run-web", every, now)
	if err != nil || legacy.ID() != tick.ID() || legacy.Matches(config.Schedule{Every: "6h30m"}, "UTC") {
		t.Fatal(legacy, err)
	}
}
