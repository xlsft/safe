package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
	"github.com/xlsft/safe/internal/transport/s3client"
)

type verification struct {
	ID, Inventory string
	Parts, Cursor int
	Rows          []repo.Snapshot
	Failed        bool
}

// History is ordered by completion time and manifest ID. An ID covers the
// immutable root. Include the receipt so approval of a hold changes the set.
func inventory(rows, expired []repo.Snapshot) string {
	retired := make(map[string]bool, len(expired))
	for _, s := range expired {
		retired[s.ID] = true
	}
	h := sha256.New()
	for _, s := range rows {
		if !retired[s.ID] {
			fmt.Fprintf(h, "%s %s %q %q\n", s.ID, s.Completed.Format(time.RFC3339Nano), s.Tag, s.Reason)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (v verification) save(c *config.Config, path string) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return local.Write(c, path, b, false)
}

func (a *App) Verify(ctx context.Context, name string, full bool) (err error) {
	c := a.Config()
	ctx = s3client.WithRetries(ctx, *c.Limits.Retries)
	v, ok := c.Stores[name]
	if !ok {
		return errors.New("unknown store")
	}
	release, e := local.Lock(c.Runtime.State, "store-"+name, true)
	if e != nil {
		return e
	}
	defer release()
	path := filepath.Join(c.Runtime.State, "verify-"+name+".json")
	var state verification
	var failed bool
	parts := 1
	if !full && v.Verify != nil {
		parts = v.Verify.Parts
	}
	defer func() {
		if err == nil {
			scope := "partial"
			if parts == 1 {
				scope = "full"
			}
			a.metrics.record(fmt.Sprintf("safe_verify_last_success_timestamp_seconds{store=%q,scope=%q}", name, scope), float64(time.Now().Unix()), false)
		}
		if err != nil {
			a.emit(event.Event{Kind: "verify_failed", Store: name})
		} else if failed && parts == 1 {
			a.emit(event.Event{Kind: "verify_recovered", Store: name})
		}
	}()
	if b, e := secret.File(path, true); e == nil {
		if json.Unmarshal(b, &state) != nil {
			return errors.New("invalid verification journal")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	failed = state.Failed
	// Invalidate the previous success before the first repository request.
	state.Failed = true
	if e = state.save(c, path); e != nil {
		if !failed && state.Cursor == 0 && state.ID != "" {
			return errors.Join(e, os.Remove(path))
		}
		return e
	}
	r, e := a.repository(ctx, c, name, nil)
	if e != nil {
		return e
	}
	if state.ID != "" && state.ID != r.ID {
		return errors.New("invalid verification journal")
	}
	rows, e := r.History(ctx, "", false)
	if e != nil {
		return e
	}
	held, e := r.History(ctx, "", true)
	if e != nil {
		return e
	}
	rows = append(rows, held...)
	if parts == 1 || state.Parts != parts || state.Rows == nil {
		state = verification{ID: r.ID, Parts: parts, Rows: rows, Failed: failed}
	}
	state.Failed = true
	if e = state.save(c, path); e != nil {
		return e
	}
	if parts > 1 {
		if e = r.CheckMany(ctx, rows, 0, 0); e != nil {
			return e
		}
	}
	if e = r.CheckMany(ctx, state.Rows, state.Cursor, parts); e != nil {
		return e
	}
	state.Failed = failed && parts > 1
	state.Cursor++
	if state.Cursor >= parts {
		state.Inventory = inventory(state.Rows, nil)
		state.Cursor = 0
		state.Rows = nil
	}
	return state.save(c, path)
}
func (a *App) Prune(ctx context.Context, name string, maintenance config.Secret, apply bool) ([]repo.Snapshot, error) {
	c := a.Config()
	store, ok := c.Stores[name]
	if !ok {
		return nil, errors.New("unknown store")
	}
	release, e := local.Lock(c.Runtime.State, "store-"+name, true)
	if e != nil {
		return nil, e
	}
	defer release()
	var st verification
	path := filepath.Join(c.Runtime.State, "verify-"+name+".json")
	if apply {
		if maintenance == (config.Secret{}) || maintenance == store.S3.Credentials {
			return nil, errors.New("separate maintenance credentials required")
		}
		store.S3.Credentials = maintenance
		clone := *c
		clone.Stores = map[string]config.Store{name: store}
		c = &clone
		b, e := secret.File(path, true)
		if e != nil || json.Unmarshal(b, &st) != nil || st.Failed || st.Cursor != 0 || st.Rows != nil || st.Inventory == "" {
			return nil, errors.New("complete a healthy verification cycle before pruning")
		}
	}
	r, e := a.repository(ctx, c, name, nil)
	if e != nil {
		return nil, e
	}
	if apply && r.ID != st.ID {
		return nil, errors.New("repository changed since verification")
	}
	rows, e := r.History(ctx, "", false)
	if e != nil {
		return nil, e
	}
	sources := map[string]config.Source{}
	for k, s := range c.Sources {
		if s.To == name {
			sources[k] = s
		}
	}
	for _, row := range rows {
		if _, ok := sources[row.Source]; !ok {
			if s, ok := lookupSource(c, row.Source); ok && s.To == name {
				sources[row.Source] = s
			}
		}
	}
	loc, e := time.LoadLocation(c.Runtime.Timezone)
	if e != nil {
		return nil, e
	}
	expired := repo.Expired(rows, sources, loc)
	if !apply {
		return expired, nil
	}
	if st.Inventory != inventory(rows, nil) {
		return nil, errors.New("inventory changed or unresolved holds remain, verify again before pruning")
	}
	if e = r.Retire(ctx, rows, expired); e != nil {
		return nil, fmt.Errorf("retirement: %w", e)
	}
	if len(expired) != 0 {
		// Carry coverage forward only for the known survivors. Never bless
		// newly discovered receipts when retrying delayed collection.
		st.Inventory = inventory(rows, expired)
		if e = st.save(c, path); e != nil {
			return expired, e
		}
	}
	return expired, r.Collect(ctx, 24*time.Hour)
}
