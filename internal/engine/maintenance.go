package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	local "github.com/xlsft/safe/internal/state"
	"github.com/xlsft/safe/internal/transport/s3client"
)

func (a *App) Verify(ctx context.Context, name string, full bool) error {
	return a.verify(ctx, name, full, 0)
}

func (a *App) verify(ctx context.Context, name string, full bool, timeout time.Duration) (err error) {
	if err := a.acquireWorker(ctx); err != nil {
		return err
	}
	var terminal string
	defer func() {
		<-a.available
		if terminal != "" {
			a.emit(event.Event{Kind: terminal, Store: name})
		}
	}()
	// Scheduled verification gets its full budget once a worker is available.
	if timeout > 0 {
		bounded, done := context.WithTimeout(ctx, timeout)
		defer done()
		ctx = bounded
	}
	c := a.Config()
	ctx = s3client.WithRetries(ctx, *c.Limits.Retries)
	v, ok := c.Stores[name]
	if !ok {
		return errors.New("unknown store")
	}
	release, e := lockStore(c, name, true)
	if e != nil {
		return e
	}
	defer release()
	path := filepath.Join(c.Runtime.State, "verify-"+name+".json")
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
			terminal = "verify_failed"
		} else if failed && parts == 1 {
			terminal = "verify_recovered"
		}
	}()
	// Revoke approval before touching the cursor. A transient read error
	// can leave the old success intact, and it may be unsafe to chmod it.
	hold := repositoryHoldPath(c, name)
	heldBefore, holdErr := holdRepository(c, hold)
	const pending = "pending"
	marker := verificationBase(path) + ".failed"
	markerID, markerErr := verificationFallback(c, path, marker)
	if markerErr == nil && markerID == "" {
		markerErr = local.Write(c, marker, []byte(`{"ID":"`+pending+`"}`), true)
	}
	markerErr = errors.Join(markerErr, holdErr)
	state, previous, e := readCursor(c, path, parts == 1)
	if e != nil {
		return errors.Join(e, markerErr)
	}
	// Reclaim abandoned pages even if space for the marker ran out.
	var cleanupErr error
	if markerErr == nil || prepareVerification(path) == nil {
		cleanupErr = reclaimPages(c, path, state.Generation)
	}
	if markerErr != nil {
		if state.ID != "" && !state.Failed {
			state.Failed = true
			if saveErr := state.save(c, path); saveErr != nil {
				return errors.Join(markerErr, saveErr, holdCursor(path, previous))
			}
		}
		return markerErr
	}
	// Before v0.3.2 the marker was the previous cursor. Carry its binding
	// into the replacement before removing the only surviving copy.
	if markerID != "" && markerID != pending {
		if state.ID != "" && state.ID != markerID {
			return errors.New("conflicting verification repository IDs")
		}
		state.ID = markerID
	}
	state.Failed = state.Failed || markerID != ""
	failed = state.Failed
	// A full check never resumes inline rows. Do not re-encode an older
	// inventory merely to set the failure flag: it may exceed today's budget.
	if parts == 1 && state.Rows != nil {
		state.Rows = nil
		state.Cursor = 0
	}
	// Invalidate the previous success before the first repository request.
	state.Failed = true
	if e = state.save(c, path); e != nil {
		if !failed && state.ID != "" {
			// Keep the same directory entry and sync the hold on the cursor.
			return errors.Join(e, holdCursor(path, previous))
		}
		return e
	}
	failed = failed || heldBefore
	if err := os.Remove(marker); err != nil {
		return err
	}
	if cleanupErr != nil {
		return cleanupErr
	}
	r, e := a.repository(ctx, c, name, nil)
	if e != nil {
		return e
	}
	if state.ID != "" && state.ID != r.ID {
		return errors.New("invalid verification journal")
	}
	live, held, pins, e := checkedHistory(ctx, c, r, "")
	if e != nil {
		return e
	}
	rows := append(live, held...)
	if rows == nil {
		rows = []repo.Snapshot{}
	}
	active := state.Generation
	current := inventory(rows, nil)
	resume := parts > 1 && state.Parts == parts && (state.Rows != nil || len(state.Pages) != 0)
	if resume && state.Inventory != current && len(pins.commits) > len(live) {
		// Another store name may have verified and pruned this repository.
		// Only restart if the frozen cycle includes a retired receipt. New
		// snapshots alone must not prevent a busy store finishing a cycle.
		retired := pins.commits
		for _, s := range live {
			delete(retired, s.ID)
		}
		if e = state.eachPage(path, func(page []repo.Snapshot) error {
			for _, s := range page {
				if retired[s.ID] {
					resume = false
					break
				}
			}
			return nil
		}); e != nil {
			return e
		}
	}
	if !resume {
		state = verification{ID: r.ID, Parts: parts, Inventory: current, Failed: true}
		if parts > 1 {
			if e = state.freeze(c, path, rows); e != nil {
				return errors.Join(e, reclaimPages(c, path, active))
			}
			if e = state.save(c, path); e != nil {
				// The rename may have succeeded before a directory sync error.
				// Re-read the committed generation on the next attempt.
				return e
			}
		}
	}
	if parts == 1 {
		e = r.CheckMany(ctx, rows, 0, 1)
	} else if e = r.CheckMany(ctx, rows, 0, 0); e == nil {
		e = state.eachPage(path, func(page []repo.Snapshot) error {
			return r.CheckMany(ctx, page, state.Cursor, parts)
		})
	}
	if e != nil {
		return e
	}
	state.Failed = failed && parts > 1
	state.Cursor++
	if state.Cursor >= parts {
		state.Cursor = 0
		state.Rows = nil
		state.Pages = nil
		state.Generation = ""
	}
	if e = state.save(c, path); e != nil {
		return e
	}
	if !state.Failed {
		if err := checkRepositoryHold(hold); err != nil {
			return err
		}
		if err := os.Remove(hold); err != nil {
			return err
		}
	}
	if active != "" && active != state.Generation {
		// The new cursor is durable. Retry cleanup on the next invocation
		// if old pages cannot be removed now.
		_ = reclaimPages(c, path, state.Generation)
	}
	return nil
}

func (a *App) Prune(ctx context.Context, name string, maintenance config.Secret, apply bool) ([]repo.Snapshot, error) {
	c := a.Config()
	store, ok := c.Stores[name]
	if !ok {
		return nil, errors.New("unknown store")
	}
	release, e := lockStore(c, name, true)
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
		st, _, e = readCursor(c, path, false)
		if e != nil || st.Failed || st.Cursor != 0 || st.Rows != nil || len(st.Pages) != 0 || st.Inventory == "" {
			return nil, errors.New("complete a healthy verification cycle before pruning")
		}
		if err := prepareVerification(path); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(verificationBase(path) + ".failed"); !os.IsNotExist(err) {
			return nil, errors.New("resolve verification failure before pruning")
		}
		hold := repositoryHoldPath(c, name)
		if _, err := os.Lstat(hold); !os.IsNotExist(err) {
			return nil, errors.New("resolve repository verification failure before pruning")
		}
		store.S3.Credentials = maintenance
		clone := *c
		clone.Stores = map[string]config.Store{name: store}
		c = &clone
	}
	r, e := a.repository(ctx, c, name, nil)
	if e != nil {
		return nil, e
	}
	if apply && r.ID != st.ID {
		return nil, errors.New("repository changed since verification")
	}
	var rows, held []repo.Snapshot
	var pins receiptPins
	if apply {
		if e = checkPublications(c, r); e != nil {
			return nil, e
		}
		rows, held, pins, e = checkedHistory(ctx, c, r, "")
	} else {
		rows, _, _, e = readCheckedHistory(ctx, c, r, "")
	}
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
	// A later LIST may omit a hold already seen in the checked history.
	if len(held) != 0 || st.Inventory != inventory(rows, nil) {
		return nil, errors.New("inventory changed or unresolved holds remain, verify again before pruning")
	}
	live, e := r.Retire(ctx, rows, expired)
	if e != nil {
		return nil, fmt.Errorf("retirement: %w", e)
	}
	if len(expired) != 0 {
		// Carry coverage forward only for the known survivors. Never bless
		// newly discovered receipts when retrying delayed collection.
		st.Inventory = inventory(live, nil)
		if e = st.save(c, path); e != nil {
			return expired, e
		}
	}
	e = r.CollectVerified(ctx, live, 24*time.Hour, pins.commits)
	if errors.Is(e, repo.ErrInventoryChanged) {
		// Even if the next listing agrees again, require a fresh verification.
		// The cursor may have been replaced above when carrying coverage forward.
		_, current, err := readCursor(c, path, false)
		if err == nil && current != nil {
			err = holdCursor(path, current)
		}
		return expired, errors.Join(e, err)
	}
	return expired, e
}
