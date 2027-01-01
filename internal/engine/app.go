package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	"golang.org/x/time/rate"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/sources/server"
	local "github.com/xlsft/safe/internal/state"
	s3target "github.com/xlsft/safe/internal/targets/s3"
)

type Options struct {
	Forward    Forward
	AllowHooks bool
	Resolve    secret.Resolver
	OnEvent    func(event.Event)
}
type App struct {
	metrics   counters
	mu        sync.RWMutex
	cfg       *config.Config
	pinned    secret.Resolver
	opts      Options
	available chan struct{}
	global    *rate.Limiter
	stop      context.CancelFunc
	life      context.Context

	runningCleanup sync.Map // source names with an in-process owner of the after hook
	incidentMu     sync.Mutex
}

func Open(ctx context.Context, c *config.Config, o Options) (*App, error) {
	if c == nil {
		return nil, errors.New("missing configuration")
	}
	c = c.Clone()
	if e := c.Validate(); e != nil {
		return nil, e
	}
	if !o.AllowHooks {
		for _, s := range c.Sources {
			if hooks(s) {
				return nil, errHooksDisabled
			}
		}
	}
	life, stop := context.WithCancel(ctx)
	return &App{cfg: c, opts: o, available: make(chan struct{}, c.Limits.Concurrency), global: limiter(c.Limits.Bandwidth), life: life, stop: stop}, nil
}
func (a *App) Close() error { a.stop(); return nil }

// Config returns an independent snapshot. Use Reload to apply changes.
func (a *App) Config() *config.Config { return a.activeConfig().Clone() }

// activeConfig is a read-only reference. Reload replaces the entire plan.
func (a *App) activeConfig() *config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *App) resolver(c *config.Config) secret.Resolver {
	if a.opts.Resolve != nil {
		return a.opts.Resolve
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.pinned != nil {
		return a.pinned
	}
	return secret.From(c).Resolve
}
func (a *App) emit(v event.Event) {
	if v.Kind == "cleanup_failed" {
		// The operator needs a local alert even without event subscribers.
		slog.Error("cleanup_failed", "source", v.Source, "retry", "safe cleanup "+v.Source+" --allow-hooks")
	}
	v.At = time.Now().UTC()
	v.Version = 1
	v.ID = repo.Nonce()
	a.enqueue(v)
	if a.opts.OnEvent != nil {
		a.opts.OnEvent(v)
	}
}

var errHooksDisabled = errors.New("hooks disabled: opt in only for trusted configuration")

func hooks(s config.Source) bool {
	return s.Server != nil && (len(s.Server.Hooks.Before) > 0 || len(s.Server.Hooks.After) > 0)
}
func limiter(s string) *rate.Limiter {
	if n := config.Bytes(s); n > 0 {
		return rate.NewLimiter(rate.Limit(n), 128<<10)
	}
	return nil
}
func (a *App) wait(l *rate.Limiter) func(context.Context, int) error {
	return func(ctx context.Context, n int) error {
		for n > 0 {
			m := min(n, 128<<10)
			for _, lim := range []*rate.Limiter{a.global, l} {
				if lim != nil {
					if e := lim.WaitN(ctx, m); e != nil {
						return e
					}
				}
			}
			n -= m
		}
		return ctx.Err()
	}
}
func (a *App) store(ctx context.Context, c *config.Config, name string, lim *rate.Limiter) (*s3target.Store, *age.X25519Identity, error) {
	return a.storeWith(ctx, c, name, lim, a.resolver(c))
}

func (a *App) storeWith(ctx context.Context, c *config.Config, name string, lim *rate.Limiter, res secret.Resolver) (*s3target.Store, *age.X25519Identity, error) {
	st, ok := c.Stores[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown store %q", name)
	}
	raw, e := res(st.Repository.Identity)
	if e != nil {
		return nil, nil, e
	}
	id, e := secret.Identity(raw)
	if e != nil {
		return nil, nil, e
	}
	client, e := s3target.New(ctx, st.S3, res)
	if e != nil {
		return nil, nil, e
	}
	wait := a.wait(lim)
	last := time.Now()
	client.Wait = func(ctx context.Context, n int) error {
		if time.Since(last) > time.Second {
			if e := local.CheckDisk(c); e != nil {
				return e
			}
			last = time.Now()
		}
		return wait(ctx, n)
	}
	return client, id, nil
}
func (a *App) repository(ctx context.Context, c *config.Config, name string, lim *rate.Limiter) (*repo.Repo, error) {
	b, id, e := a.store(ctx, c, name, lim)
	if e != nil {
		return nil, e
	}
	return repo.Open(ctx, b, c.Stores[name], id)
}
func (a *App) Init(ctx context.Context, name string) error {
	c := a.activeConfig()
	keys := recoveryKeys{resolve: a.resolver(c)}
	if c.Recovery != nil && c.Recovery.To == name {
		var err error
		keys, err = a.loadRecoveryKeys(c)
		if err != nil {
			return fmt.Errorf("prepare recovery before creating %q: %w", name, err)
		}
	}
	b, id, e := a.storeWith(ctx, c, name, nil, keys.resolve)
	if e != nil {
		return e
	}
	storeID := repo.Nonce()
	var sealed []byte
	recipients := []*age.X25519Recipient{id.Recipient()}
	if c.Recovery != nil {
		v, e := secret.Public(c.Recovery.Recipient)
		if e != nil {
			return e
		}
		if v.String() == id.Recipient().String() {
			return errors.New("use independent recovery identity")
		}
		recipients = append(recipients, v)
		if c.Recovery.To == name {
			sealed, e = a.prepareRecovery(ctx, c, v, storeID, keys)
			if e != nil {
				return fmt.Errorf("prepare recovery before creating %q: %w", name, e)
			}
		}
	}
	if e = repo.InitWithID(ctx, b, c.Stores[name], storeID, sealed, recipients...); e != nil {
		return e
	}
	r, e := repo.Open(ctx, b, c.Stores[name], id)
	if e == nil && r.ID != storeID {
		e = repo.ErrCorrupt
	}
	if e != nil {
		return fmt.Errorf("store %q created but readback failed; check store access before continuing: %w", name, e)
	}
	a.acceptKeys(c, keys)
	return nil
}

// Validate stores, build the bundle and publish it from one keychain read.
// A concurrent keychain put belongs to the next export.
type recoveryKeys struct {
	entries map[string][]byte
	resolve secret.Resolver
}

func (a *App) loadRecoveryKeys(c *config.Config) (recoveryKeys, error) {
	chain := secret.From(c)
	keys := recoveryKeys{resolve: a.opts.Resolve}
	if c.Recovery.Keychain {
		var err error
		keys.entries, err = chain.Entries()
		if err != nil {
			return recoveryKeys{}, err
		}
	}
	if keys.resolve == nil {
		keys.resolve = chain.ResolverFor(keys.entries)
	}
	return keys, nil
}

func (a *App) acceptKeys(c *config.Config, keys recoveryKeys) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// An export begun before Reload must not update a newer plan.
	if a.cfg == c && keys.entries != nil {
		a.pinned = keys.resolve
	}
}

type Recovery struct {
	Network json.RawMessage `json:",omitempty"`
	Plan    []byte
	Entries map[string][]byte
	Stores  map[string]string
}

func (a *App) ExportRecovery(ctx context.Context) (string, error) {
	c := a.activeConfig()
	v := c.Recovery
	if v == nil {
		return "", errors.New("recovery policy missing")
	}
	target, e := secret.Public(v.Recipient)
	if e != nil {
		return "", e
	}
	keys, e := a.loadRecoveryKeys(c)
	if e != nil {
		return "", e
	}
	sealed, e := a.prepareRecovery(ctx, c, target, "", keys)
	if e != nil {
		return "", e
	}
	client, e := s3target.New(ctx, c.Stores[v.To].S3, keys.resolve)
	if e != nil {
		return "", e
	}
	key, e := repo.PublishRecovery(ctx, client, sealed)
	if e == nil {
		a.acceptKeys(c, keys)
	}
	return key, e
}

// During init the recovery target has no descriptor yet. The same fresh ID
// and recipient are used for its envelope and this pre-sealed bundle.
func (a *App) prepareRecovery(ctx context.Context, c *config.Config, target *age.X25519Recipient, pendingID string, keys recoveryKeys) ([]byte, error) {
	plan, e := c.RecoveryYAML()
	if e != nil {
		return nil, e
	}
	bundle := Recovery{Plan: plan, Stores: map[string]string{}, Entries: keys.entries}
	if c.Node != nil {
		bundle.Network, e = networkInventory(c)
		if e != nil {
			return nil, e
		}
	}
	for k := range c.Stores {
		if pendingID != "" && k == c.Recovery.To {
			bundle.Stores[k] = pendingID
			continue
		}
		client, id, e := a.storeWith(ctx, c, k, nil, keys.resolve)
		if e != nil {
			return nil, e
		}
		r, e := repo.Open(ctx, client, c.Stores[k], id)
		if e != nil {
			return nil, fmt.Errorf("store %q must be initialized and readable before recovery export: %w", k, e)
		}
		if e = r.CheckRecovery(ctx, target); e != nil {
			return nil, fmt.Errorf("store %q (%s): %w", k, r.ID, e)
		}
		bundle.Stores[k] = r.ID
	}
	b, e := json.Marshal(bundle)
	if e != nil {
		return nil, e
	}
	if len(b) > 16<<20 {
		return nil, errors.New("recovery bundle exceeds limit")
	}
	return secret.Seal(b, target)
}

func (a *App) Snapshots(ctx context.Context, store string, held bool) ([]repo.Snapshot, error) {
	c := a.activeConfig()
	r, e := a.repository(ctx, c, store, nil)
	if e != nil {
		return nil, e
	}
	rows, holds, _, e := readCheckedHistory(ctx, c, r, "")
	if e != nil {
		return nil, e
	}
	if held {
		rows = holds
	}
	counts := map[string]int{}
	for i, v := range rows {
		counts[v.Source]++
		s, _ := lookupSource(c, v.Source)
		n := s.Tags
		if n > 0 && counts[v.Source] > n {
			rows[i].Tag = ""
		}
	}
	return rows, nil
}
func (a *App) Lookup(ctx context.Context, store, ref string) (*repo.Repo, repo.Snapshot, error) {
	return a.lookup(ctx, a.Config(), store, ref)
}

func (a *App) lookup(ctx context.Context, c *config.Config, store, ref string) (*repo.Repo, repo.Snapshot, error) {
	var s repo.Snapshot
	var src string
	var tags int
	if strings.Contains(ref, "@") {
		name, sel, e := repo.Split(ref)
		if e != nil {
			return nil, s, e
		}
		source, ok := lookupSource(c, name)
		if ok {
			if store != "" && store != source.To {
				return nil, s, errors.New("selector does not belong to this store")
			}
			store, tags = source.To, source.Tags
		} else if store == "" || len(sel) != 64 || len(c.Sources) != 0 || len(c.Receive) != 0 {
			// A store-only recovery plan can pin a source and full ID.
			// Tags and live receiver policies still require a known source.
			return nil, s, repo.ErrMissing
		}
		src, ref = name, sel
	}
	r, e := a.repository(ctx, c, store, nil)
	if e != nil {
		return nil, s, e
	}
	if src == "" || len(ref) == 64 {
		s, e = r.ResolveID(ctx, src, ref)
	} else {
		rows, _, _, err := readCheckedHistory(ctx, c, r, src)
		if err != nil {
			return r, s, err
		}
		s, e = r.ResolveFrom(ctx, rows, ref, tags)
	}
	return r, s, e
}
func (a *App) Restore(ctx context.Context, store, ref, dest string) error {
	cfg := a.activeConfig()
	if _, ok := cfg.Stores[store]; !ok {
		return errors.New("unknown store")
	}
	release, e := lockStore(cfg, store, false)
	if e != nil {
		return e
	}
	defer release()
	r, s, e := a.lookup(ctx, cfg, store, ref)
	if e != nil {
		return e
	}
	if s.Kind == "server" {
		return server.Restore(ctx, dest, func(add server.Sink) error { return r.Each(ctx, s, add) })
	}
	if !strings.HasPrefix(dest, "s3://") {
		return errors.New("object restore requires s3://bucket/prefix/")
	}
	name, prefix, _ := strings.Cut(strings.TrimPrefix(dest, "s3://"), "/")
	if name == "" || prefix != "" && !strings.HasSuffix(prefix, "/") {
		return errors.New("invalid destination")
	}
	c := a.activeConfig()
	dst := config.S3{Profile: "default", Bucket: name, Prefix: prefix}
	for _, st := range c.Stores {
		if config.Overlap(dst, st.S3) {
			return errors.New("destination overlaps archive")
		}
	}
	for name, src := range c.Sources {
		if src.S3 != nil && overlapsSource(dst, *src.S3) {
			return fmt.Errorf("destination overlaps source %q", name)
		}
	}
	b, e := s3target.New(ctx, dst, a.resolver(c))
	if e != nil {
		return e
	}
	if e = b.Walk(ctx, "", func(string, time.Time) error { return errors.New("destination is not empty") }); e != nil {
		return e
	}
	b.Wait = a.wait(nil)
	return b.RestoreSnapshot(ctx, s.Prefix, func(visit func(repo.Entry, io.Reader) error) error {
		return r.Each(ctx, s, visit)
	})
}

// A restore prefix can contain an included subtree even when the prefix
// itself is outside the selection. Masked includes do not count.
func overlapsSource(dst, src config.S3) bool {
	if dst.Bucket != src.Bucket {
		return false
	}
	if strings.HasPrefix(src.Prefix, dst.Prefix) || src.Select(dst.Prefix) {
		return true
	}
	for _, include := range src.Include {
		key := src.Prefix + include
		if strings.HasPrefix(key, dst.Prefix) && src.Select(key) {
			return true
		}
	}
	return false
}
