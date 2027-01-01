package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xlsft/safe/config"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// Expired calculates the union independently per source, newest first.
func Expired(rows []Snapshot, sources map[string]config.Source, loc *time.Location) []Snapshot {
	seen := map[string]map[string]map[string]bool{}
	var out []Snapshot
	for _, s := range rows {
		policy, ok := sources[s.Source]
		if !ok || policy.Tags == 0 && len(policy.Keep) == 0 {
			continue
		}
		t := s.Completed.In(loc)
		year, week := t.ISOWeek()
		if seen[s.Source] == nil {
			seen[s.Source] = map[string]map[string]bool{}
		}
		retain := false
		for kind, bucket := range map[string]string{"last": s.ID, "daily": t.Format("2006-01-02"), "weekly": fmt.Sprintf("%d-%d", year, week), "monthly": t.Format("2006-01"), "yearly": t.Format("2006")} {
			n := policy.Keep[kind]
			if kind == "last" {
				n = max(n, policy.Tags)
			}
			if n == 0 {
				continue
			}
			m := seen[s.Source][kind]
			if m == nil {
				m = map[string]bool{}
				seen[s.Source][kind] = m
			}
			if len(m) < n && !m[bucket] {
				m[bucket] = true
				retain = true
			}
		}
		if !retain {
			out = append(out, s)
		}
	}
	return out
}

// Only collect objects identified by an explicit retirement. Unknown uploads stay untouched.
func (r *Repo) Refs(ctx context.Context, s Snapshot, fn func(string) error) error {
	it, e := r.Iterator(ctx, s)
	if e != nil {
		return e
	}
	p := r.scope(s.Source) + "manifests/"
	if e = fn(p + s.ID); e != nil {
		return e
	}
	for {
		if len(it.items) == 0 && it.next != "" {
			if e = fn(p + it.next); e != nil {
				return e
			}
		}
		item, e := it.Next()
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		if item.Block != nil {
			if e = fn(r.blockPath(s.Source, item.Block.ID)); e != nil {
				return e
			}
		}
	}
}

// Retire returns the survivors in the verified History order, including
// when this pass only needs to retry earlier retirements.
func (r *Repo) Retire(ctx context.Context, all, expired []Snapshot) ([]Snapshot, error) {
	held, e := r.History(ctx, "", true)
	if e != nil {
		return nil, e
	}
	if len(held) > 0 {
		return nil, errors.New("repository has unresolved holds")
	}
	if len(expired) == 0 {
		return all, nil
	}
	retiring := make(map[string]bool, len(expired))
	for _, s := range expired {
		retiring[s.ID] = true
	}
	var live []Snapshot
	survives := make(map[string]bool)
	for _, s := range all {
		if !retiring[s.ID] {
			live = append(live, s)
			survives[s.Source] = true
		}
	}
	// Reject the entire plan before writing any marker, even if the
	// retention policy supplied by the caller was invalid.
	for _, s := range expired {
		if !survives[s.Source] {
			return nil, fmt.Errorf("cannot retire the last snapshot of %q", s.Source)
		}
	}
	if e = r.CheckMany(ctx, expired, 0, 0); e != nil {
		return nil, e
	}
	// A successful HEAD cannot establish that the remaining copy is readable.
	if e = r.CheckMany(ctx, live, 0, 1); e != nil {
		return nil, e
	}
	for _, s := range expired {
		if e := r.put(ctx, r.record(s, "retired"), []byte(s.ID)); e != nil {
			return nil, e
		}
	}
	return live, nil
}

var ErrInventoryChanged = errors.New("snapshot inventory changed during pruning, verify again")

// Collect retries outstanding retirements only after a grace period. Preserve
// retired manifests as the audit trail needed to retry interrupted deletes.
func (r *Repo) Collect(ctx context.Context, live []Snapshot, grace time.Duration) error {
	return r.CollectVerified(ctx, live, grace, nil)
}

// CollectVerified also matches all commit IDs against the initial inventory.
// A stale listing may omit both a retirement and its corresponding commit.
func (r *Repo) CollectVerified(ctx context.Context, live []Snapshot, grace time.Duration, verified map[string]bool) error {
	held, e := r.History(ctx, "", true)
	if e != nil {
		return e
	}
	if len(held) > 0 {
		return errors.New("unresolved holds")
	}
	commits := make(map[string]bool)
	listed, e := r.ObserveHistory(ctx, "", false, func(s Snapshot) {
		commits[s.ID] = true
	})
	if e != nil {
		return e
	}
	// A truncated second listing must never shrink the set of protected
	// blocks. An unexpected addition may also reference a deletion candidate.
	if !slices.Equal(listed, live) || verified != nil && !maps.Equal(commits, verified) {
		return ErrInventoryChanged
	}
	for _, s := range live {
		delete(commits, s.ID)
		if e = r.Check(ctx, s, 0, 0); e != nil {
			return e
		}
	}
	// Discover every retirement before sweeping. An old snapshot may share
	// a block with a younger retirement listed later, even in another source.
	protected := live[:len(live):len(live)]
	var pending []Snapshot
	cutoff := time.Now().Add(-grace)
	e = r.Storage.Walk(ctx, "v1/", func(k string, t time.Time) error {
		if !strings.Contains(k, "/retired/") {
			return nil
		}
		if t.IsZero() {
			return errors.New("retirement timestamp missing from storage listing")
		}
		id, e := r.get(ctx, k, 256)
		if e != nil {
			return e
		}
		if !commits[string(id)] {
			return ErrInventoryChanged
		}
		delete(commits, string(id))
		done := strings.Replace(k, "/retired/", "/collected/", 1)
		if previous, e := r.get(ctx, done, 256); e == nil {
			if string(previous) != string(id) {
				return ErrCorrupt
			}
			return nil
		} else if !errors.Is(e, ErrMissing) {
			return e
		}
		key := strings.Replace(k, "/retired/", "/commits/", 1)
		b, e := r.get(ctx, key, maxMeta)
		if e != nil {
			return e
		}
		var s Snapshot
		if json.Unmarshal(b, &s) != nil || s.ID != string(id) || r.record(s, "retired") != k {
			return ErrCorrupt
		}
		if grace > 0 && t.After(cutoff) {
			protected = append(protected, s)
		} else {
			pending = append(pending, s)
		}
		return nil
	})
	if e != nil {
		return e
	}
	// HEAD hid these commits from live history, but LIST did not supply
	// their retirement times. Their blocks may still be within grace.
	if len(commits) != 0 {
		return ErrInventoryChanged
	}
	checked := false
	candidates := map[string]bool{}
	type receipt struct {
		key string
		id  []byte
	}
	var completed []receipt
	sweep := func() error {
		if len(candidates) == 0 && len(completed) == 0 {
			return nil
		}
		for _, s := range protected {
			if e := r.Refs(ctx, s, func(k string) error { delete(candidates, k); return nil }); e != nil {
				return e
			}
		}
		// The grace period may have elapsed since retirement. Authenticate
		// the live payload once, just before the first destructive batch.
		if !checked && len(candidates) > 0 {
			if e := r.CheckMany(ctx, live, 0, 1); e != nil {
				return e
			}
			checked = true
		}
		for k := range candidates {
			if e := r.Storage.Head(ctx, k); errors.Is(e, ErrMissing) {
				// An interrupted batch may have deleted this block. Confirm
				// absence before a false 404 can permanently skip it.
				if _, err := r.get(ctx, k, maxBlock+1); errors.Is(err, ErrMissing) {
					continue
				} else if err != nil {
					return err
				}
				return fmt.Errorf("HEAD and GET disagree for retired block %s, retry pruning", k)
			} else if e != nil {
				return e
			}
			if e := r.Storage.Delete(ctx, k); e != nil {
				return e
			}
		}
		// A snapshot shared with a live receipt will be reconsidered
		// through that receipt when it too is retired.
		for _, done := range completed {
			if e := r.put(ctx, done.key, done.id); e != nil {
				return e
			}
		}
		completed = completed[:0]
		clear(candidates)
		return nil
	}
	for _, s := range pending {
		e = r.Refs(ctx, s, func(key string) error {
			if strings.Contains(key, "/blocks/") {
				candidates[key] = true
			}
			if len(candidates) >= 4096 {
				return sweep()
			}
			return nil
		})
		if e != nil {
			return e
		}
		completed = append(completed, receipt{r.record(s, "collected"), []byte(s.ID)})
		if len(completed) >= 4096 {
			if e = sweep(); e != nil {
				return e
			}
		}
	}
	return sweep()
}
