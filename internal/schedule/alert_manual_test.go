package schedule

import (
	"testing"
	"time"

	"github.com/xlsft/safe/config"
)

func TestAlertDueAfterManualRecovery(t *testing.T) {
	c := &config.Config{}
	c.Defaults()
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	now := time.Now().UTC()
	tick, err := Load(c, "run-web", config.Schedule{Every: "1h"}, now)
	if err != nil {
		t.Fatal(err)
	}
	// A retry for the first occurrence remains pending, but a manual
	// backup already covered it. The next interval is now overdue.
	tick.Due = tick.Next
	tick.AlertFrom = now.Add(time.Hour)
	tick.Alert = true
	if err := tick.Save(c); err != nil {
		t.Fatal(err)
	}
	next, err := Load(c, "run-web", config.Schedule{Every: "2h"}, now.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !next.Alert || !next.AlertDue().Equal(tick.AlertFrom) || !next.Due.IsZero() ||
		!next.Next.Equal(now.Add(90*time.Minute)) {
		t.Fatal(next)
	}
}
