package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	opts      Options
	available chan struct{}
	global    *rate.Limiter
	stop      context.CancelFunc
	life      context.Context
}

func Open(ctx context.Context, c *config.Config, o Options) (*App, error) {
	if e := c.Validate(); e != nil {
		return nil, e
	}
	if !o.AllowHooks {
		for _, s := range c.Sources {
			if hooks(s) {
				return nil, errors.New("hooks disabled: opt in only for trusted configuration")
			}
		}
	}
	life, stop := context.WithCancel(ctx)
	return &App{cfg: c, opts: o, available: make(chan struct{}, c.Limits.Concurrency), global: limiter(c.Limits.Bandwidth), life: life, stop: stop}, nil
}
func (a *App) Close() error           { a.stop(); return nil }
func (a *App) Config() *config.Config { a.mu.RLock(); defer a.mu.RUnlock(); return a.cfg }
func (a *App) resolver(c *config.Config) secret.Resolver {
	if a.opts.Resolve != nil {
		return a.opts.Resolve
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
	st, ok := c.Stores[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown store %q", name)
	}
	res := a.resolver(c)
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
	c := a.Config()
	b, id, e := a.store(ctx, c, name, nil)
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
			sealed, e = a.prepareRecovery(ctx, c, v, storeID)
			if e != nil {
				return fmt.Errorf("prepare recovery before creating %q: %w", name, e)
			}
		}
	}
	if e = repo.InitWithID(ctx, b, c.Stores[name], storeID, recipients...); e != nil {
		return e
	}
	r, e := repo.Open(ctx, b, c.Stores[name], id)
	if e == nil && r.ID != storeID {
		e = repo.ErrCorrupt
	}
	if e != nil {
		return fmt.Errorf("store %q created but readback failed; check store access before continuing: %w", name, e)
	}
	if sealed != nil {
		if _, e = publishRecovery(ctx, b, sealed); e != nil {
			return fmt.Errorf("store %q created but recovery publication failed; correct the error and run safe recovery-export: %w", name, e)
		}
	}
	return nil
}

type Recovery struct {
	Network json.RawMessage `json:",omitempty"`
	Plan    []byte
	Entries map[string][]byte
	Stores  map[string]string
}

func (a *App) ExportRecovery(ctx context.Context) (string, error) {
	c := a.Config()
	v := c.Recovery
	if v == nil {
		return "", errors.New("recovery policy missing")
	}
	target, e := secret.Public(v.Recipient)
	if e != nil {
		return "", e
	}
	sealed, e := a.prepareRecovery(ctx, c, target, "")
	if e != nil {
		return "", e
	}
	client, e := s3target.New(ctx, c.Stores[v.To].S3, a.resolver(c))
	if e != nil {
		return "", e
	}
	return publishRecovery(ctx, client, sealed)
}

// During init the recovery target has no descriptor yet. The same fresh ID
// and recipient are used for its envelope and this pre-sealed bundle.
func (a *App) prepareRecovery(ctx context.Context, c *config.Config, target *age.X25519Recipient, pendingID string) ([]byte, error) {
	plan, e := c.RecoveryYAML()
	if e != nil {
		return nil, e
	}
	bundle := Recovery{Plan: plan, Stores: map[string]string{}}
	if c.Node != nil {
		bundle.Network, e = networkInventory(c)
		if e != nil {
			return nil, e
		}
	}
	if c.Recovery.Keychain {
		bundle.Entries, e = secret.From(c).Entries()
		if e != nil {
			return nil, e
		}
	}
	for k := range c.Stores {
		if pendingID != "" && k == c.Recovery.To {
			bundle.Stores[k] = pendingID
			continue
		}
		client, id, e := a.store(ctx, c, k, nil)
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

func publishRecovery(ctx context.Context, client *s3target.Store, sealed []byte) (string, error) {
	key := fmt.Sprintf("v1/recovery/%x.age", sha256.Sum256(sealed))
	if e := client.Create(ctx, key, sealed); e != nil {
		return "", e
	}
	check, e := client.Get(ctx, key, 17<<20)
	if e != nil {
		return "", e
	}
	if !bytes.Equal(check, sealed) {
		return "", repo.ErrCorrupt
	}
	return key, nil
}
func (a *App) Snapshots(ctx context.Context, store string, held bool) ([]repo.Snapshot, error) {
	r, e := a.repository(ctx, a.Config(), store, nil)
	if e != nil {
		return nil, e
	}
	rows, e := r.History(ctx, "", held)
	if e != nil {
		return nil, e
	}
	counts := map[string]int{}
	for i, v := range rows {
		counts[v.Source]++
		s, _ := lookupSource(a.Config(), v.Source)
		n := s.Tags
		if n > 0 && counts[v.Source] > n {
			rows[i].Tag = ""
		}
	}
	return rows, nil
}
func (a *App) Lookup(ctx context.Context, store, ref string) (*repo.Repo, repo.Snapshot, error) {
	c := a.Config()
	var s repo.Snapshot
	if strings.Contains(ref, "@") {
		src, sel, e := repo.Split(ref)
		if e != nil {
			return nil, s, e
		}
		source, ok := lookupSource(c, src)
		if !ok {
			return nil, s, repo.ErrMissing
		}
		r, e := a.repository(ctx, c, source.To, nil)
		if e != nil {
			return nil, s, e
		}
		s, e = r.Resolve(ctx, src, sel, source.Tags)
		return r, s, e
	}
	r, e := a.repository(ctx, c, store, nil)
	if e != nil {
		return nil, s, e
	}
	rows, e := r.History(ctx, "", false)
	if e != nil {
		return nil, s, e
	}
	for _, row := range rows {
		if row.ID == ref {
			return r, row, r.ValidateRoot(ctx, row)
		}
	}
	return nil, s, repo.ErrMissing
}
func (a *App) Restore(ctx context.Context, store, ref, dest string) error {
	cfg := a.Config()
	if strings.Contains(ref, "@") {
		name, _, e := repo.Split(ref)
		if e != nil {
			return e
		}
		if source, ok := lookupSource(cfg, name); !ok || source.To != store {
			return errors.New("selector does not belong to this store")
		}
	}
	if _, ok := cfg.Stores[store]; !ok {
		return errors.New("unknown store")
	}
	release, e := local.Lock(cfg.Runtime.State, "store-"+store, false)
	if e != nil {
		return e
	}
	defer release()
	r, s, e := a.Lookup(ctx, store, ref)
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
	c := a.Config()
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
	return r.Each(ctx, s, func(v repo.Entry, rd io.Reader) error { return b.Restore(ctx, v, rd, s.Prefix) })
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
