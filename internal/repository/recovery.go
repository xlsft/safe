package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// ResolveID follows the immutable root to its one publication receipt. An
// unreadable receipt for another run must not prevent disaster recovery.
func (r *Repo) ResolveID(ctx context.Context, source, id string) (Snapshot, error) {
	if !validHash(id) {
		return Snapshot{}, ErrMissing
	}
	key := r.scope(source) + "manifests/" + id
	if source == "" && r.Config.Repository.Deduplication == "source" {
		// Without a source name the partition is unknown. List keys only,
		// and refuse to choose among conflicting copies of the same ID.
		key = ""
		err := r.Storage.Walk(ctx, "v1/by-source/", func(k string, _ time.Time) error {
			if strings.HasSuffix(k, "/manifests/"+id) {
				if key != "" {
					return ErrCorrupt
				}
				key = k
			}
			return nil
		})
		if err != nil {
			return Snapshot{}, err
		}
		if key == "" {
			return Snapshot{}, ErrMissing
		}
	}
	raw, err := r.get(ctx, key, maxMeta)
	if err != nil {
		return Snapshot{}, err
	}
	var root Root
	if json.Unmarshal(raw, &root) != nil || !cleanKey(root.Source) || !cleanKey(root.Run) ||
		key != r.scope(root.Source)+"manifests/"+id {
		return Snapshot{}, ErrCorrupt
	}
	if source != "" && root.Source != source {
		return Snapshot{}, ErrMissing
	}
	receipt, err := r.get(ctx, r.record(Snapshot{Root: root}, "commits"), maxMeta)
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	if json.Unmarshal(receipt, &s) != nil || s.ID != id || validateRootBytes(s, raw) != nil {
		return Snapshot{}, ErrCorrupt
	}
	retired, err := r.recordExists(ctx, s, "retired")
	if err != nil {
		return Snapshot{}, err
	}
	if retired {
		return Snapshot{}, ErrMissing
	}
	return s, nil
}
