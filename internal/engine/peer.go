package engine

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/sources/bucket"
	"github.com/xlsft/safe/internal/sources/server"
	"github.com/xlsft/safe/internal/state"
	"github.com/xlsft/safe/internal/transport"
	"github.com/xlsft/safe/internal/transport/s3client"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Offer carries only the selection fingerprint and retention settings.
// Paths, login details and hook commands never leave the sender's plan.
type Offer struct {
	MayRetry                                     bool `json:"-"` // Local retry budget, never part of the saved route.
	Probe                                        bool
	Source, Target, Run, Kind, Selection, Prefix string
	Tags                                         int
	Keep                                         map[string]int
	Guard                                        config.Guard
}
type Capture func(server.Sink) error

// ErrParentOffline is only returned before capture and hooks start.
var ErrParentOffline = errors.New("parent unavailable")

// ErrRescan marks a partial stream discarded for another attempt of the same run.
var ErrRescan = errors.New("sender restarting S3 scan")

type Forward func(context.Context, Offer, Capture) (repo.Snapshot, error)

func offer(name, run string, s config.Source) Offer {
	q := Offer{Source: name, Target: s.Parent, Run: run, Kind: "server", Selection: selection(s), Tags: s.Tags, Guard: s.Guard, Keep: maps.Clone(s.Keep)}
	if s.S3 != nil {
		q.Kind = "s3"
		q.Prefix = s.S3.Prefix
	}
	return q
}

func (a *App) forward(ctx context.Context, c *config.Config, name, run string, s config.Source) (repo.Snapshot, bool, error) {
	if a.opts.Forward == nil {
		return repo.Snapshot{}, false, errors.New("parent route needs a connected Safe service")
	}
	q := offer(name, run, s)
	captured := false
	wait := a.wait(limiter(s.Limits.Bandwidth))
	send := func(add server.Sink) error {
		captured = true
		if s.S3 != nil {
			if e := requireCleanupDone(c, name); e != nil {
				return e
			}
			b, e := s3client.New(ctx, *s.S3, a.resolver(c))
			if e != nil {
				return e
			}
			b.Wait = wait
			return bucket.Capture(ctx, b, add)
		}
		return a.capture(ctx, c, name, s, func(v repo.Entry, r io.Reader) error { return add(v, transport.Throttled{Ctx: ctx, R: r, Wait: wait}) })
	}
	var snap repo.Snapshot
	attempt := func(mayRetry bool) error {
		var err error
		captured = false
		q.MayRetry = mayRetry
		snap, err = a.opts.Forward(ctx, q, send)
		return err
	}
	var err error
	if s.S3 != nil {
		err = bucket.RetryStream(ctx, *s.Limits.Retries, attempt)
	} else {
		err = attempt(false)
	}
	// An early receipt for this Run already reached a terminal state.
	return snap, !captured && snap.Run == run && snap.ID != "", err
}

type policy struct {
	Owner, Store, Target string
	Tags                 int
	Keep                 map[string]int
	Guard                config.Guard
}

func (p policy) source(c *config.Config) config.Source {
	return config.Source{To: p.Store, Tags: p.Tags, Keep: p.Keep, Guard: p.Guard, Limits: c.Limits}
}

type incoming struct {
	Offer
	policy  policy
	capture Capture
}

var peerName = regexp.MustCompile("^[a-z][a-z0-9_]{0,62}[.][a-z][a-z0-9_]{0,62}$")
var runID = regexp.MustCompile("^([0-9a-f]{32}|[0-9a-f]{64})$")
var percent = regexp.MustCompile("^([0-9]|[1-9][0-9]|100)%$")

func policyPath(c *config.Config, name string) string {
	return filepath.Join(c.Runtime.State, "received", name+".json")
}
func lookupSource(c *config.Config, name string) (config.Source, bool) {
	if !peerName.MatchString(name) {
		s, ok := c.Sources[name]
		return s, ok
	}
	b, e := secret.File(policyPath(c, name), true)
	var p policy
	if e != nil || json.Unmarshal(b, &p) != nil {
		return config.Source{}, false
	}
	v := c.Receive[p.Target]
	return p.source(c), v.To == p.Store && slices.Contains(v.Allow, strings.Replace(name, ".", "/", 1))
}

// Receive serializes publication through the same locks and guard checks as
// local capture. owner and node must come from the authenticated session.
func (a *App) Receive(ctx context.Context, node, owner string, q Offer, capture Capture) (repo.Snapshot, error) {
	c := a.Config()
	v := c.Receive[q.Target]
	name := node + "." + q.Source
	if owner == "" || !peerName.MatchString(name) || !slices.Contains(v.Allow, node+"/"+q.Source) || !runID.MatchString(q.Run) || !runID.MatchString(q.Selection) || q.Tags < 0 || config.Bytes(q.Guard.MinSize) < 0 || q.Guard.MaxDeletion != "" && !percent.MatchString(q.Guard.MaxDeletion) || q.Kind != "s3" && (q.Kind != "server" || q.Prefix != "") {
		return repo.Snapshot{}, errors.New("invalid incoming source")
	}
	for k, n := range q.Keep {
		if n < 1 || !slices.Contains([]string{"last", "daily", "weekly", "monthly", "yearly"}, k) {
			return repo.Snapshot{}, errors.New("invalid retention")
		}
	}
	p := policy{owner, v.To, q.Target, q.Tags, q.Keep, q.Guard}
	path := policyPath(c, name)
	if q.Probe {
		// A read must never create or replace the source's policy.
		raw, err := secret.File(path, true)
		var saved policy
		unbound := os.IsNotExist(err)
		// Only deterministic schedule IDs can refer to a missed admission on
		// a previous route. A manual nonce still requires a recorded binding.
		if unbound && len(q.Run) != 64 {
			return repo.Snapshot{}, ErrUnconfirmed
		}
		if !unbound && (err != nil || json.Unmarshal(raw, &saved) != nil || !reflect.DeepEqual(saved, p)) {
			return repo.Snapshot{}, errors.New("receiver policy or node identity changed")
		}
		return a.lookupReceipt(ctx, c, name, q.Run, p.source(c), unbound)
	}
	b, _ := json.Marshal(p)
	if err := state.Write(c, path, b, true); err != nil {
		old, e := secret.File(path, true)
		var saved policy
		if e != nil || json.Unmarshal(old, &saved) != nil || !reflect.DeepEqual(saved, p) {
			return repo.Snapshot{}, errors.New("receiver policy or node identity changed")
		}
	}
	snap, err := a.execute(ctx, name, q.Run, &incoming{q, p, capture})
	return snap, publicationResult(err)
}

// RunOccurrence reuses an ID when a network command is delivered again.
func (a *App) RunOccurrence(ctx context.Context, name, id string) (repo.Snapshot, error) {
	if !runID.MatchString(id) {
		return repo.Snapshot{}, errors.New("invalid occurrence")
	}
	return a.run(ctx, name, id)
}

// RunCommand admits a polled command only to a parent route. A reload may
// withdraw that route during the poll, but cannot redirect an admitted run.
func RunCommand(ctx context.Context, a *App, name, id string) error {
	c := a.activeConfig()
	if c.Sources[name].Parent == "" || !runID.MatchString(id) {
		return errors.New("invalid network command")
	}
	_, err := a.executePlan(ctx, c, name, id, nil)
	return err
}
