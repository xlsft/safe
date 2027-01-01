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

type Tick struct {
	Key, Revision     string
	Next, Due, Missed time.Time
	Alert             bool
	AlertFrom         time.Time `json:",omitzero"`
	Unconfirmed       bool      `json:",omitempty"`
	LastAttempt       string    `json:",omitempty"`
	ReviewRun         string    `json:",omitempty"`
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
func (t Tick) Save(c *config.Config) error {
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
	// A backward clock transition can revisit several matching minutes.
	// Compare in the configured zone since a reloaded Due has a fixed offset.
	const minute = "200601021504"
	handled := t.Due.In(now.Location()).Format(minute)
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
		if t.Matches(s, c.Runtime.Timezone) {
			return &t, nil
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	// A schedule revision replaces occurrences, but only a new approved
	// backup can close an open incident for the source.
	var missed time.Time
	if t.Alert {
		missed = t.AlertDue()
	}
	t = Tick{Key: k, Revision: revision(s, c.Runtime.Timezone), Next: now, Alert: t.Alert, Missed: missed}
	if s.Cron != "" {
		if e = t.Advance(s, now); e != nil {
			return nil, e
		}
	}
	return &t, t.Save(c)
}
