package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

// ConfirmRecovery uses a rescue descriptor on a trusted recovery machine.
// Never load the offline identity into the worker to perform this step.
func (a *App) ConfirmRecovery(ctx context.Context, store string) (string, error) {
	c := a.Config()
	if c.Recovery != nil || len(c.Sources) != 0 || c.Node != nil {
		return "", errors.New("use a store-only recovery descriptor with the original offline identity")
	}
	r, e := a.repository(ctx, c, store, nil)
	if e != nil {
		return "", e
	}
	if e = r.ConfirmRecovery(ctx); e != nil {
		return "", e
	}
	return r.ID, nil
}

// RecoverBundle accepts a digest obtained independently of the untrusted store.
// It never executes the restored configuration or writes out cleartext entries.
func (a *App) RecoverBundle(ctx context.Context, store, digest, dest string) error {
	if b, e := hex.DecodeString(digest); e != nil || len(b) != 32 {
		return errors.New("supply a trusted SHA-256 generation ID")
	}
	if !filepath.IsAbs(dest) || dest == "/" || filepath.Clean(dest) != dest {
		return errors.New("recovery requires a fresh directory with a clean absolute path")
	}
	c := a.Config()
	b, id, e := a.store(ctx, c, store, nil)
	if e != nil {
		return e
	}
	sealed, e := b.Get(ctx, "v1/recovery/"+digest+".age", 17<<20)
	if e != nil {
		return e
	}
	if fmt.Sprintf("%x", sha256.Sum256(sealed)) != digest {
		return errors.New("untrusted recovery generation")
	}
	raw, e := secret.Open(sealed, id)
	if e != nil {
		return e
	}
	var v Recovery
	if json.Unmarshal(raw, &v) != nil || len(v.Plan) == 0 {
		return errors.New("no recoverable YAML plan")
	}
	r, e := a.repository(ctx, c, store, nil)
	if e != nil {
		return e
	}
	if v.Stores[store] != r.ID {
		return errors.New("store identity mismatch")
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = os.Mkdir(dest, 0700); e != nil {
		return e
	}
	if e = secret.Atomic(filepath.Join(dest, "safe.yaml"), v.Plan, true); e != nil {
		return e
	}
	if v.Network != nil {
		if e = secret.Atomic(filepath.Join(dest, "network-review.json"), v.Network, true); e != nil {
			return e
		}
	}
	if v.Entries != nil {
		keys := secret.Chain{File: filepath.Join(dest, "keychain.age"), Key: filepath.Join(dest, "private", "safe.agekey")}
		if e = keys.InitWithEntries(ctx, v.Entries); e != nil {
			return e
		}
	}
	if _, e = config.Load(filepath.Join(dest, "safe.yaml")); e != nil {
		return fmt.Errorf("review recovered settings: %w", e)
	}
	return ctx.Err()
}

// Inventory is for offline review only. Do not resurrect expired sessions,
// pending jobs or one-time invitations from an old recovery generation.
func networkInventory(c *config.Config) (json.RawMessage, error) {
	var v struct {
		Network  string
		Members  json.RawMessage
		Policies map[string]json.RawMessage
	}
	b, e := secret.File(filepath.Join(c.Runtime.State, "network", "registry.json"), true)
	if e == nil {
		if e = json.Unmarshal(b, &v); e != nil {
			return nil, e
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	v.Policies = map[string]json.RawMessage{}
	for _, receiver := range c.Receive {
		for _, name := range receiver.Allow {
			raw, e := secret.File(policyPath(c, strings.Replace(name, "/", ".", 1)), true)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return nil, e
			}
			v.Policies[name] = raw
		}
	}
	return json.Marshal(v)
}
