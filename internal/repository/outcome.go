package repository

import (
	"context"
	"encoding/json"
	"errors"
)

var ErrRetired = errors.New("snapshot retired")
var ErrRejected = errors.New("snapshot rejected")

// Outcome reads a single run even after its receipt leaves active history.
// A commit supersedes its hold. A pending hold has a nonempty Reason.
// ErrMissing is reserved for a run with no receipt or terminal marker.
func (r *Repo) Outcome(ctx context.Context, source, run string) (Snapshot, error) {
	key := Snapshot{Root: Root{Source: source, Run: run}}
	for _, state := range []struct {
		kind, marker string
		terminal     error
	}{
		{"commits", "retired", ErrRetired},
		{"holds", "rejected", ErrRejected},
	} {
		raw, err := r.get(ctx, r.record(key, state.kind), maxMeta)
		if err != nil && !errors.Is(err, ErrMissing) {
			return Snapshot{}, err
		}
		id, markerErr := r.get(ctx, r.record(key, state.marker), 256)
		if markerErr != nil && !errors.Is(markerErr, ErrMissing) {
			return Snapshot{}, markerErr
		}
		if err != nil && markerErr != nil {
			continue
		}
		var s Snapshot
		if json.Unmarshal(raw, &s) != nil || !validHash(s.ID) || s.Source != source || s.Run != run || (s.Reason != "") != (state.kind == "holds") {
			return Snapshot{}, ErrCorrupt
		}
		if markerErr == nil {
			if string(id) != s.ID {
				return Snapshot{}, ErrCorrupt
			}
			return s, state.terminal
		}
		return s, nil
	}
	return Snapshot{}, ErrMissing
}
