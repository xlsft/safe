package config

import (
	"testing"
	"time"
)

func TestStrictCronFields(t *testing.T) {
	now := time.Date(2026, 1, 1, 15, 5, 0, 0, time.UTC)
	for _, spec := range []string{
		"0 *-5 * * *", "0 *-5/2 * * *", "0 1-3,*-5 * * *",
		"0 1,,2 * * *", "0 3, * * *", "0 ,1 * * *", "0 */0 * * *",
		"0 65 * * *", "0 1 * *", "@daily",
	} {
		if next, err := (Schedule{Cron: spec}).Next(now); err == nil {
			t.Errorf("accepted %q as %v", spec, next)
		}
	}
	for _, spec := range []string{"*/10  15 * * *", "0,10,20 12-18/3 * * 1-5", "10/15 * * * *"} {
		next, err := (Schedule{Cron: spec}).Next(now)
		if err != nil || !next.Equal(now.Add(5*time.Minute)) {
			t.Errorf("%q: %v, %v", spec, next, err)
		}
	}
}
