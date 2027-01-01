package repository

import (
	"context"
	"errors"
)

// The authenticated root entry records mount boundaries in the reader's
// namespace. Only load the first page of each tree, never its file contents.
func (r *Repo) treeMounts(ctx context.Context, s Snapshot) ([][]byte, error) {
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
	return first.Entry.Mounts, nil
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
	names, e := r.treeMounts(ctx, next)
	if e != nil {
		return e
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		seen[string(name)] = true
	}
	for _, name := range old {
		if !seen[string(name)] {
			return errors.New("previously captured mount is missing")
		}
	}
	return nil
}
