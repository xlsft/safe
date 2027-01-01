package repository

import (
	"context"
	"errors"
	"fmt"
)

// The authenticated root entry records mount boundaries in the reader's
// namespace. Only load the first page of each tree, never its file contents.
func (r *Repo) treeMounts(ctx context.Context, s Snapshot) (map[string]bool, error) {
	it, e := r.Iterator(ctx, s)
	if e != nil || s.Count == 0 {
		return nil, e
	}
	first, e := it.Next()
	if e != nil {
		return nil, e
	}
	if first.Entry == nil {
		return nil, ErrCorrupt
	}
	if !first.Entry.isRoot() {
		return nil, nil
	}
	seen := make(map[string]bool, len(first.Entry.Mounts))
	for _, name := range first.Entry.Mounts {
		seen[string(name)] = true
	}
	return seen, nil
}

func (r *Repo) checkMountBaseline(ctx context.Context, s Snapshot, rows []Snapshot) error {
	if len(rows) == 0 || s.Kind != "server" || rows[0].Kind != "server" || rows[0].Selection != s.Selection {
		return nil
	}
	return r.requirePreviousMounts(ctx, rows[0], s)
}

func (r *Repo) requirePreviousMounts(ctx context.Context, prev, next Snapshot) error {
	old, e := r.treeMounts(ctx, prev)
	if e != nil || len(old) == 0 {
		return e
	}
	seen, e := r.treeMounts(ctx, next)
	if e != nil {
		return e
	}
	for name := range old {
		if !seen[name] {
			return errors.New("previously captured mount is missing")
		}
	}
	return nil
}

// RequireMounts checks a held tree against the current plan, which may have
// gained required volumes since capture without changing the path selection.
func (r *Repo) RequireMounts(ctx context.Context, s Snapshot, want []string) error {
	seen, err := r.treeMounts(ctx, s)
	if err != nil {
		return err
	}
	for _, name := range want {
		if !seen[name] {
			return fmt.Errorf("missing required mount %q", name)
		}
	}
	return nil
}
