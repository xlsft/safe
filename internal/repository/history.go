package repository

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
)

func (r *Repo) record(s Snapshot, kind string) string {
	return r.scope(s.Source) + kind + "/" + r.mac("source", []byte(s.Source)) + "/" + s.Run
}
func (r *Repo) recordExists(ctx context.Context, s Snapshot, kind string) (bool, error) {
	key := r.record(s, kind)
	if kind != "rejected" {
		err := r.Storage.Head(ctx, key)
		if errors.Is(err, ErrMissing) {
			return false, nil
		}
		if err != nil || kind != "retired" {
			return err == nil, err
		}
	}
	// Both decisions hide receipts. Authenticate the exact snapshot ID
	// before filtering history, including before any further retirement.
	id, err := r.get(ctx, key, 256)
	if kind == "rejected" && errors.Is(err, ErrMissing) {
		return false, nil
	}
	if err == nil && string(id) != s.ID {
		return false, ErrCorrupt
	}
	return err == nil, err
}
func (r *Repo) History(ctx context.Context, source string, held bool) ([]Snapshot, error) {
	return r.ObserveHistory(ctx, source, held, nil)
}

// ObserveHistory also reports authenticated receipts hidden by later decisions.
func (r *Repo) ObserveHistory(ctx context.Context, source string, held bool, observe func(Snapshot)) ([]Snapshot, error) {
	return r.history(ctx, source, held, observe, nil)
}

// ObserveHolds reports decisions even when the corresponding commit is missing
// from LIST. The caller can then reject inconsistent inventories before pruning.
func (r *Repo) ObserveHolds(ctx context.Context, source string, observe func(Snapshot), decision func(Snapshot, string) error) ([]Snapshot, error) {
	return r.history(ctx, source, true, observe, decision)
}

func (r *Repo) history(ctx context.Context, source string, held bool, observe func(Snapshot), decision func(Snapshot, string) error) ([]Snapshot, error) {
	var rows []Snapshot
	kind := "commits"
	if held {
		kind = "holds"
	}
	prefix := "v1/"
	if source != "" {
		prefix = r.scope(source) + kind + "/" + r.mac("source", []byte(source)) + "/"
	} else if r.Config.Repository.Deduplication == "store" {
		prefix = "v1/shared/" + kind + "/"
	}
	e := r.Storage.Walk(ctx, prefix, func(k string, _ time.Time) error {
		if !strings.Contains(k, "/"+kind+"/") {
			return nil
		}
		b, e := r.get(ctx, k, maxMeta)
		if e != nil {
			return e
		}
		var s Snapshot
		if json.Unmarshal(b, &s) != nil || !validHash(s.ID) || r.record(s, kind) != k || source != "" && s.Source != source {
			return ErrCorrupt
		}
		if observe != nil {
			observe(s)
		}
		if held {
			for _, state := range []string{"commits", "rejected"} {
				yes, e := r.recordExists(ctx, s, state)
				if yes && decision != nil {
					return decision(s, state)
				}
				if e != nil || yes {
					return e
				}
			}
		}
		if yes, e := r.recordExists(ctx, s, "retired"); e != nil || yes {
			return e
		}
		rows = append(rows, s)
		return nil
	})
	if e != nil {
		return nil, e
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Completed.Equal(b.Completed) {
			return a.ID > b.ID
		}
		return a.Completed.After(b.Completed)
	})
	return rows, nil
}
func (r *Repo) Resolve(ctx context.Context, source, key string, tags int) (Snapshot, error) {
	rows, e := r.History(ctx, source, false)
	if e != nil {
		return Snapshot{}, e
	}
	return r.ResolveFrom(ctx, rows, key, tags)
}

// ResolveFrom selects from one source's checked, ordered commits without a second LIST.
func (r *Repo) ResolveFrom(ctx context.Context, rows []Snapshot, key string, tags int) (Snapshot, error) {
	for i, s := range rows {
		if key == s.ID || key == "latest" && i == 0 || s.Tag != "" && key == s.Tag && (tags == 0 || i < tags) {
			return s, r.ValidateRoot(ctx, s)
		}
	}
	return Snapshot{}, ErrMissing
}
func (r *Repo) Check(ctx context.Context, s Snapshot, part, total int) error {
	return r.check(ctx, s, part, total, nil)
}

// CheckMany bounds the reuse index independently of snapshot size. Eviction
// can cause extra reads but cannot make an unchecked block look verified.
func (r *Repo) CheckMany(ctx context.Context, rows []Snapshot, part, total int) error {
	seen := make(map[string]int)
	for _, s := range rows {
		if e := r.check(ctx, s, part, total, seen); e != nil {
			return e
		}
	}
	return nil
}
func (r *Repo) check(ctx context.Context, s Snapshot, part, total int, seen map[string]int) error {
	it, e := r.Iterator(ctx, s)
	if e != nil {
		return e
	}
	var left, count, size int64
	for {
		v, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if v.Entry != nil {
			if left != 0 || v.Entry.Size < 0 {
				return ErrCorrupt
			}
			left = v.Entry.Size
			count++
			size += left
			continue
		}
		ref := *v.Block
		left -= int64(ref.Length)
		if left < 0 {
			return ErrCorrupt
		}
		key := r.blockPath(s.Source, ref.ID)
		if size, ok := seen[key]; ok {
			if size != ref.Length {
				return ErrCorrupt
			}
			continue
		}
		id, _ := hex.DecodeString(ref.ID[:8])
		if total > 0 && int(binary.BigEndian.Uint32(id))%total == part {
			_, e = r.ReadBlock(ctx, s.Source, ref)
		} else {
			e = r.Storage.Head(ctx, r.blockPath(s.Source, ref.ID))
		}
		if e != nil {
			return fmt.Errorf("verify block %s: %w", ref.ID, e)
		}
		if seen != nil {
			if len(seen) >= 32768 {
				clear(seen)
			}
			seen[key] = ref.Length
		}
	}
	if left != 0 || count != s.Count || size != s.Bytes {
		return ErrCorrupt
	}
	return nil
}
func (r *Repo) Commit(ctx context.Context, s Snapshot, reason string) (Snapshot, error) {
	// A successful HEAD does not prove that a new or reused block is readable.
	if e := r.CheckMany(ctx, []Snapshot{s}, 0, 1); e != nil {
		return s, e
	}
	return r.publish(ctx, s, reason, false)
}

// publish writes a receipt only after the caller has verified the payload.
func (r *Repo) publish(ctx context.Context, s Snapshot, reason string, review bool) (Snapshot, error) {
	kind := "commits"
	if reason != "" {
		kind = "holds"
		s.Reason = reason
	} else {
		s.Reason = ""
		for n := 12; n <= 64; n++ {
			s.Tag = s.ID[:n]
			p := r.scope(s.Source) + "tags/" + r.mac("source", []byte(s.Source)) + "/" + s.Tag
			e := r.put(ctx, p, []byte(s.ID))
			if e == nil {
				break
			}
			if !errors.Is(e, ErrExists) || n == 64 {
				return s, e
			}
		}
	}
	// Deadlines and interval coalescing use the receipt time. Both payload
	// verification and tag reservation must finish before we stamp it.
	if s.Completed.IsZero() {
		s.Completed = time.Now().UTC()
	}
	b, e := json.Marshal(s)
	if e != nil {
		return s, e
	}
	return s, r.putReceipt(ctx, Publication{Snapshot: s, Review: review}, kind, b)
}
func (r *Repo) Review(ctx context.Context, source, id string, approve bool) error {
	rows, e := r.History(ctx, source, true)
	if e != nil {
		return e
	}
	approved, e := r.History(ctx, source, false)
	if e != nil {
		return e
	}
	_, e = r.ReviewGuarded(ctx, approved, rows, id, approve, nil)
	return e
}

// ReviewGuarded uses the inventory checked under the exclusive store lock.
// The guard pins the active plan for the final decision, after payload reads.
func (r *Repo) ReviewGuarded(ctx context.Context, approved, rows []Snapshot, id string, approve bool, guard func(Snapshot) (func(), error)) (Snapshot, error) {
	for _, s := range rows {
		if s.ID != id {
			continue
		}
		if approve {
			check := []Snapshot{s}
			var baseline string
			if len(approved) > 0 {
				baseline = approved[0].ID
				check = append(check, approved[0])
			}
			if baseline != s.Baseline {
				return Snapshot{}, errors.New("approval baseline changed")
			}
			// Older versions could hold an incomplete tree before checking mounts.
			if e := r.checkMountBaseline(ctx, s, approved); e != nil {
				return Snapshot{}, e
			}
			if e := r.CheckMany(ctx, check, 0, 1); e != nil {
				return Snapshot{}, e
			}
		}
		if guard != nil {
			release, err := guard(s)
			if err != nil {
				return Snapshot{}, err
			}
			defer release()
		}
		if !approve {
			return s, r.putReceipt(ctx, Publication{Snapshot: s, Review: true, Reject: true}, "rejected", []byte(s.ID))
		}
		s.Completed = time.Time{} // Approval publishes a new receipt for the same root.
		if r.Retry != nil {
			s.Completed = r.Retry.Completed
		}
		return r.publish(ctx, s, "", true)
	}
	return Snapshot{}, ErrMissing
}

// The server root carries restore metadata even when no path was selected.
func (v Entry) isRoot() bool {
	return v.Kind == "dir" && string(v.Path) == "."
}

// Compare bounded batches so even millions of file names fit a small worker.
func (r *Repo) Guard(ctx context.Context, s Snapshot, c config.Source) (string, error) {
	rows, e := r.History(ctx, s.Source, false)
	if e != nil {
		return "", e
	}
	return r.GuardAgainst(ctx, s, c, rows)
}

// GuardAgainst uses the exact baseline checked before capture.
func (r *Repo) GuardAgainst(ctx context.Context, s Snapshot, c config.Source, rows []Snapshot) (string, error) {
	if err := r.checkMountBaseline(ctx, s, rows); err != nil {
		return "", err
	}
	if s.Count == 0 {
		return "empty", nil
	}
	if s.Kind == "server" && s.Count == 1 && s.Bytes == 0 {
		var rootOnly bool
		if err := r.Each(ctx, s, func(v Entry, _ io.Reader) error {
			rootOnly = v.isRoot()
			return nil
		}); err != nil {
			return "", err
		}
		if rootOnly {
			return "empty", nil
		}
	}
	if s.LogicalSize() < config.Bytes(c.Guard.MinSize) {
		return "min_size", nil
	}
	if len(rows) == 0 {
		return "", nil
	}
	prev := rows[0]
	if prev.Selection != s.Selection {
		return "selection_changed", nil
	}
	if c.Guard.MaxDeletion == "" || prev.Count == 0 {
		return "", nil
	}
	threshold, _ := strconv.ParseInt(strings.TrimSuffix(c.Guard.MaxDeletion, "%"), 10, 64)
	var missing, paths int64
	batch := map[string]bool{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		e := r.Each(ctx, s, func(v Entry, _ io.Reader) error { delete(batch, string(v.Path)); return nil })
		missing += int64(len(batch))
		clear(batch)
		return e
	}
	e := r.Each(ctx, prev, func(v Entry, _ io.Reader) error {
		if v.isRoot() {
			return nil
		}
		paths++
		batch[string(v.Path)] = true
		if len(batch) >= 8192 {
			return flush()
		}
		return nil
	})
	if e != nil {
		return "", e
	}
	if e = flush(); e != nil {
		return "", e
	}
	if missing*100 > paths*threshold {
		return "max_deletion", nil
	}
	return "", nil
}
