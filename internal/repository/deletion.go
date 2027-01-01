package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const deleting = "v1/deleting/"

// A canceled DELETE may reach the store after a later backup. Each request
// owns a distinct fence, so a successful retry cannot clear the earlier one.
func (r *Repo) deleteBlock(ctx context.Context, key string) error {
	marker := deleting + hash([]byte(key)) + "/" + Nonce()
	if err := r.put(ctx, marker, []byte(key)); err != nil {
		return err
	}
	b, err := r.get(ctx, marker, int64(len(key)))
	if err != nil {
		return err
	}
	if string(b) != key {
		return ErrCorrupt
	}
	err = r.Storage.Delete(ctx, key)
	if err != nil && !refused(err) {
		return fmt.Errorf("unconfirmed block deletion %s: %w", marker, err)
	}
	return errors.Join(err, r.Storage.Delete(ctx, marker))
}

// The store lock excludes collection for the lifetime of a writer. Load
// outstanding fences once, without an extra S3 request per data block.
func (w *Writer) loadDeletions() error {
	fences := make(map[string]string)
	err := w.r.Storage.Walk(w.ctx, deleting, func(key string, _ time.Time) error {
		digest, _, ok := strings.Cut(strings.TrimPrefix(key, deleting), "/")
		if !ok || !validHash(digest) {
			return ErrCorrupt
		}
		if len(fences) >= 4096 {
			return errors.New("too many unconfirmed block deletions")
		}
		fences[digest] = key
		return nil
	})
	if err == nil {
		w.deletions = fences
	}
	return err
}
