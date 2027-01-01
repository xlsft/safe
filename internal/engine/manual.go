package engine

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/schedule"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/state"
)

// A manual run may belong to a different process. Publish its success under
// the source lock, leaving the scheduler as the sole writer of the tick.
func manualPath(c *config.Config, name string) string {
	s := c.Sources[name]
	store := c.Stores[s.To].S3
	route := fmt.Appendf(nil, "%q %q %q %q", s.To, store.Profile, store.Bucket, store.Prefix)
	if s.Parent != "" {
		route = fmt.Appendf(nil, "%q %q %q %q", s.Parent, c.Node.Network, c.Node.Parent, c.Node.Name)
	}
	return filepath.Join(c.Runtime.State, "manual", fmt.Sprintf("%s-%x.time", name, sha256.Sum256(route)))
}

func recordManual(c *config.Config, name string, completed time.Time) {
	data, err := completed.UTC().MarshalText()
	if err == nil {
		err = state.Write(c, manualPath(c, name), data, false)
	}
	if err != nil {
		// Notification state must never turn a published backup into a failure.
		slog.Warn("could not record manual backup for alert recovery", "source", name)
	}
}

func (a *App) recoverManual(c *config.Config, t *schedule.Tick) bool {
	name, ok := strings.CutPrefix(t.Key, "run-")
	// Check the first eligible interval before opening an incident, even
	// when no scheduled attempt has reported a failure yet.
	if !ok || t.AlertDue().After(time.Now()) {
		return false
	}
	data, err := secret.File(manualPath(c, name), true)
	var completed time.Time
	if err != nil || completed.UnmarshalText(data) != nil ||
		completed.After(time.Now()) || completed.Before(t.AlertDue()) {
		return false
	}
	// Pending admissions and receipt probes still need their original Run ID.
	// Only move the alert deadline past the intervals covered by this backup.
	next := *t
	if !completed.Before(t.Next) {
		loc, _ := time.LoadLocation(c.Runtime.Timezone)
		if next.Advance(c.Sources[name].Schedule, completed.In(loc)) != nil {
			return false
		}
	}
	a.recoverTick(c, t, completed)
	t.ReviewRun = ""
	t.AlertFrom = next.Next
	return true
}
