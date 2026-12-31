package engine

import (
	"context"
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
			terminal = "verify_failed"
		} else if failed && parts == 1 {
			terminal = "verify_recovered"
		}
	}()
	if e := checkJournalPath(c, path); e != nil {
		return e
	}
	if b, e := secret.File(path, true); e == nil {
		if json.Unmarshal(b, &state) != nil {
			return errors.New("invalid verification journal")
		}
	} else if !os.IsNotExist(e) {
		// Older versions could write a journal too large to reopen.
		// Only a fresh full scan can replace such a private journal.
		info, statErr := os.Lstat(path)
		if parts != 1 || statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() <= journalLimit {
			return e
		}
		state.Failed = true
	}
	// The cursor lives outside the page directory. Invalidate it even
	// when the directory itself is unavailable or its permissions changed.
	marker := verificationBase(path) + ".failed"
	hasMarker, err := verificationFallback(c, path, marker)
	if err != nil {
		if state.ID != "" && !state.Failed {
			state.Failed = true
			if saveErr := state.save(c, path); saveErr != nil {
				return errors.Join(err, saveErr, os.Remove(path))
			}
		}
		return err
	}
	state.Failed = state.Failed || hasMarker
	// Reclaim abandoned writes before reserving space even for the failure flag.
	cleanupErr := reclaimPages(c, path, state.Generation)
	failed = state.Failed
	// A full check never resumes inline rows. Do not re-encode an older
	// inventory merely to set the failure flag: it may exceed today's budget.
	if parts == 1 {
		state.Rows = nil
	}
	// Invalidate the previous success before the first repository request.
	state.Failed = true
	if e = state.save(c, path); e != nil {
		if !failed && state.ID != "" {
			// Rename needs no second copy of the journal. Its presence
			// preserves the full-check requirement across restarts.
			if moveErr := os.Rename(path, marker); moveErr != nil {
				return errors.Join(e, moveErr, os.Remove(path))
			}
		}
		return e
	}
	if hasMarker {
		if err := os.Remove(marker); err != nil {
			return err
		}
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
	rows, e := r.History(ctx, "", false)
	if e != nil {
		return e
	}
	held, e := r.History(ctx, "", true)
	if e != nil {
		return e
	}
	rows = append(rows, held...)
	if rows == nil {
		rows = []repo.Snapshot{}
	}
	active := state.Generation
	if parts == 1 || state.Parts != parts || state.Rows == nil && len(state.Pages) == 0 || state.Inventory == "" {
		state = verification{ID: r.ID, Parts: parts, Inventory: inventory(rows, nil), Failed: true}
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
		if err := checkJournalPath(c, path); err != nil {
			return nil, err
		}
		if err := prepareVerification(path); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(verificationBase(path) + ".failed"); !os.IsNotExist(err) {
			return nil, errors.New("resolve verification failure before pruning")
		}
		store.S3.Credentials = maintenance
		clone := *c
		clone.Stores = map[string]config.Store{name: store}
		c = &clone
		b, e := secret.File(path, true)
		if e != nil || json.Unmarshal(b, &st) != nil || st.Failed || st.Cursor != 0 || st.Rows != nil || len(st.Pages) != 0 || st.Inventory == "" {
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
