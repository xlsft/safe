package engine

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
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

// A command can be reconciled after a route change or a newer manual run.
func recordCommandProbe(c *config.Config, q Offer, snap repo.Snapshot, outcome error) error {
	name := q.Source
	if q.Target == "" || c.Sources[name].Parent != q.Target || outcome != nil && !errors.Is(outcome, ErrHeld) {
		return outcome
	}
	release, err := state.Lock(c.Runtime.State, "run-"+name, true)
	if errors.Is(err, state.ErrBusy) {
		// Leave the command journal pending for another read-only probe.
		return ErrUnconfirmed
	}
	if err != nil {
		slog.Warn("could not record command for alert recovery", "source", name)
		return outcome
	}
	defer release()
	recordParentManual(c, q, snap, outcome)
	return outcome
}

func recordManual(c *config.Config, name string, completed time.Time) {
	recordManualReceipt(c, name, completed, completed)
}

// A reviewed backup covers intervals through the original hold, but the
// deadline is judged at approval. Ordinary checkpoints remain one timestamp.
func recordManualReceipt(c *config.Config, name string, completed, covered time.Time) {
	// Delayed parent replies must not displace a newer capture, even when
	// approval of the older one happened more recently.
	if c.Sources[name].Parent != "" {
		if _, previous, ok := readManual(c, name); ok && previous.After(covered) {
			return
		}
	}
	data, err := completed.UTC().MarshalText()
	if err == nil && !covered.Equal(completed) {
		data, err = covered.UTC().AppendText(append(data, '\n'))
	}
	if err == nil {
		err = state.Write(c, manualPath(c, name), data, false)
	}
	if err != nil {
		// Notification state must never turn a published backup into a failure.
		slog.Warn("could not record manual backup for alert recovery", "source", name)
	}
}

func readManual(c *config.Config, name string) (completed, covered time.Time, ok bool) {
	data, err := secret.File(manualPath(c, name), true)
	stamp, hold, reviewed := bytes.Cut(data, []byte("\n"))
	if err != nil || completed.UnmarshalText(stamp) != nil || completed.After(time.Now()) {
		return time.Time{}, time.Time{}, false
	}
	covered = completed
	if reviewed && (covered.UnmarshalText(hold) != nil || covered.After(completed)) {
		return time.Time{}, time.Time{}, false
	}
	return completed, covered, true
}

func (a *App) recoverManual(c *config.Config, t *schedule.Tick) bool {
	name, ok := strings.CutPrefix(t.Key, "run-")
	// Check the first eligible interval before opening an incident, even
	// when no scheduled attempt has reported a failure yet.
	if !ok || t.AlertDue().After(time.Now()) {
		return false
	}
	completed, covered, ok := readManual(c, name)
	if !ok || covered.Before(t.AlertDue()) {
		return false
	}
	// Pending admissions and receipt probes still need their original Run ID.
	// Only move the alert deadline past the intervals covered by this backup.
	next := *t
	if !completed.Equal(covered) && t.AlertDue().Before(t.Next) {
		// Missed can predate several failed attempts. Reject a candidate
		// whose next uncovered interval has already been attempted.
		next.Next = t.AlertDue()
	}
	if !covered.Before(next.Next) {
		loc, _ := time.LoadLocation(c.Runtime.Timezone)
		if next.Advance(c.Sources[name].Schedule, covered.In(loc)) != nil || next.Next.Before(t.Next) {
			return false
		}
	}
	a.manualParentMetric(name, c.Sources[name], completed)
	a.recoverTick(c, t, completed)
	t.ReviewRun = ""
	t.AlertFrom = next.Next
	return true
}
