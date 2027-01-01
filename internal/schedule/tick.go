// Package schedule maintains durable cron and interval occurrences.
package schedule

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
)

// Keep only routing metadata, never credentials, with a pending occurrence.
type destination struct {
	Store, Parent, Location string
}

func route(c *config.Config, s config.Source) destination {
	st := c.Stores[s.To].S3
	address := []string{st.Profile, st.Bucket, st.Prefix}
	if s.Parent != "" && c.Node != nil {
		address = []string{c.Node.Network, c.Node.Parent, c.Node.Name}
	}
	raw, _ := json.Marshal(address)
	return destination{s.To, s.Parent, fmt.Sprintf("%x", sha256.Sum256(raw))}
}

type Tick struct {
	Key, Revision     string
	Next, Due, Missed time.Time
	Alert             bool
	Route             destination `json:",omitzero"`
	AlertFrom         time.Time   `json:",omitzero"`
	BeforeCapture     bool        `json:",omitempty"`
	Unconfirmed       bool        `json:",omitempty"`
	LastAttempt       string      `json:",omitempty"`
	ReviewRun         string      `json:",omitempty"`
	ReviewRoute       destination `json:",omitzero"`
}

// AlertDue skips occurrences already covered by a manual backup, even
// when the scheduler is still retrying an older occurrence.
func (t Tick) AlertDue() time.Time {
	due := t.Missed
	if due.IsZero() {
		due = t.Next
	}
	if due.Before(t.AlertFrom) {
		return t.AlertFrom
	}
	return due
}

func (t Tick) ID() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(t.Key+t.Revision+t.Due.UTC().String())))
}

// Destination selects the receipt's route for a review, even if a later
// occurrence has already used a different destination.
func (t Tick) Destination() destination {
	if t.Due.IsZero() {
		return t.ReviewRoute
	}
	return t.Route
}

// Source returns the original destination with current access settings.
// A removed or repointed destination cannot establish a missing receipt.
func (t Tick) Source(c *config.Config) (config.Source, bool) {
	s := c.Sources[strings.TrimPrefix(t.Key, "run-")]
	dest := t.Destination()
	if dest == (destination{}) {
		return s, true // Journals written before routing was recorded.
	}
	s.To, s.Parent = dest.Store, dest.Parent
	return s, dest == route(c, s)
}

func (t *Tick) Save(c *config.Config) error {
	if t.ReviewRun == "" {
		t.ReviewRoute = destination{}
	} else if t.Due.IsZero() && t.Route != (destination{}) {
		// Transfer the completed occurrence's route before releasing it.
		// A reload may already have redirected the source.
		t.ReviewRoute = t.Route
	}
	if t.Due.IsZero() {
		t.Route = destination{}
	} else if name, ok := strings.CutPrefix(t.Key, "run-"); ok && t.Route == (destination{}) {
		t.Route = route(c, c.Sources[name])
	}
	b, e := json.Marshal(t)
	if e != nil {
		return e
	}
	return local.Write(c, filepath.Join(c.Runtime.State, "ticks", t.Key+".json"), b, false)
}
func (t *Tick) Advance(s config.Schedule, now time.Time) error {
	if s.Every != "" {
		d, e := time.ParseDuration(s.Every)
		if e != nil || d <= 0 {
			return errors.New("invalid interval")
		}
		t.Next = t.Next.Add((now.Sub(t.Next)/d + 1) * d)
		return nil
	}
	next, e := s.Next(now)
	if e != nil {
		return e
	}
	// Coalescing covers every local minute from the occurrence through now.
	// A reloaded occurrence can have a fixed offset, so use the configured zone.
	const minute = "200601021504"
	due := t.Due
	if due.IsZero() {
		due = t.Next // Manual coverage can precede scheduled admission.
	}
	handled := max(due.In(now.Location()).Format(minute), now.Format(minute))
	// If the clock rolled back during the run, the last minute before
	// the transition can be later on the wall clock than either endpoint.
	if start, _ := now.ZoneBounds(); start.After(due) {
		handled = max(handled, start.Add(-time.Nanosecond).Format(minute))
	}
	for e == nil && next.Format(minute) <= handled {
		next, e = s.Next(next)
	}
	t.Next = next
	return e
}
func revision(s config.Schedule, zone string) string {
	if s.Every != "" {
		return "|" + s.Every + "|"
	}
	return s.Cron + "||" + zone
}

// Matches also accepts interval journals from versions that included a
// timezone. Preserve their exact revision because it is part of the Run ID.
func (t Tick) Matches(s config.Schedule, zone string) bool {
	want := revision(s, zone)
	if s.Every != "" {
		return strings.HasPrefix(t.Revision, want)
	}
	return t.Revision == want
}

func Load(c *config.Config, k string, s config.Schedule, now time.Time) (*Tick, error) {
	var t Tick
	b, e := secret.File(filepath.Join(c.Runtime.State, "ticks", k+".json"), true)
	if e == nil {
		if json.Unmarshal(b, &t) != nil || t.Key != k {
			return nil, errors.New("bad scheduler journal")
		}
		if t.Unconfirmed || t.Matches(s, c.Runtime.Timezone) {
			return &t, nil
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	// A schedule revision replaces occurrences, but only a new approved
	// backup can close an open incident for the source.
	next := Tick{Key: k, Revision: revision(s, c.Runtime.Timezone), Next: now}
	if t.Alert {
		next.Alert, next.Missed = true, t.AlertDue()
		// Run IDs depend on the revision that created the candidate.
		next.LastAttempt, next.ReviewRun = t.LastAttempt, t.ReviewRun
		next.ReviewRoute = t.ReviewRoute
	}
	if s.Cron != "" {
		// A new schedule has no covered minutes, even during a clock change.
		if next.Next, e = s.Next(now); e != nil {
			return nil, e
		}
	}
	return &next, next.Save(c)
}
