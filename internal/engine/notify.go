package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/integration/heartbeat"
	"github.com/xlsft/safe/integration/telegram"
	"github.com/xlsft/safe/integration/webhook"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
)

func (a *App) enqueue(v event.Event) {
	c := a.Config()
	for name, adapter := range c.Integrations {
		if !slices.Contains(adapter.Events, v.Kind) {
			continue
		}
		var err error
		if v.Kind == "expired" || v.Kind == "recovered" {
			err = a.enqueueIncident(c, name, v)
		} else {
			err = queueEvent(c, name, v)
		}
		if err != nil {
			a.metrics.add("safe_integration_dropped_total", name, 1)
			slog.Warn("delivery queue full or unavailable", "integration", name)
		}
	}
}

func queueEvent(c *config.Config, name string, v event.Event) error {
	file := fmt.Sprintf("%020d-%s.json", v.At.UnixNano(), v.ID)
	b, _ := json.Marshal(v)
	return local.Enqueue(c, filepath.Join(c.Runtime.State, "outbox", name, file), b, 256)
}

func (a *App) send(ctx context.Context, c *config.Config, v config.Integration, ev event.Event) error {
	resolve := a.resolver(c)
	// A custom resolver predates context-aware delivery. Only wait for its
	// result while this delivery is live. The callback may finish later, but
	// cannot dispatch the event or hold the worker open.
	if a.opts.Resolve != nil && ctx.Done() != nil {
		resolve = func(key config.Secret) ([]byte, error) {
			type result struct {
				data []byte
				err  error
			}
			ready := make(chan result, 1)
			go func() { data, err := a.opts.Resolve(key); ready <- result{data, err} }()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case r := <-ready:
				return r.data, r.err
			}
		}
	}
	switch {
	case v.Heartbeat != nil:
		b, e := resolve(v.Heartbeat.URL)
		if e != nil {
			return e
		}
		return heartbeat.Ping(ctx, string(b))
	case v.Telegram != nil:
		b, e := resolve(v.Telegram.Token)
		if e != nil {
			return e
		}
		return telegram.Send(ctx, string(b), v.Telegram.Chat, ev)
	default:
		var token []byte
		if v.Webhook.Token != (config.Secret{}) {
			var e error
			token, e = resolve(v.Webhook.Token)
			if e != nil {
				return e
			}
		}
		return webhook.Send(ctx, v.Webhook.URL, string(token), ev)
	}
}

// Older queue entries may carry their own deadline. Preserve it even if a
// subscription change means we will discard this event.
type queuedEvent struct {
	event.Event
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// Keep the FIFO prefix and JSON payload unchanged. Renaming a queue entry
// needs no temporary file, even when the scratch reservation is exhausted.
func moveQueued(src, dst string) error {
	if src == dst {
		return nil
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		return errors.New("outbox destination unavailable")
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func retryPath(c *config.Config, name string) string {
	return filepath.Join(c.Runtime.State, "retry", name)
}

// Persist the minimum delay independently of the rejected event. The named
// adapter can restart with a different event filter or no queue (heartbeat).
func saveRetry(c *config.Config, name string, err error) time.Time {
	rejection, ok := errors.AsType[*webhook.Rejection](err)
	if !ok || rejection.RetryAfter <= 0 {
		return time.Time{}
	}
	deadline := time.Now().UTC().Add(rejection.RetryAfter)
	if local.Write(c, retryPath(c, name), []byte(deadline.Format(time.RFC3339Nano)), false) != nil {
		slog.Warn("could not persist integration cooldown", "integration", name)
	}
	return deadline
}

func waitUntil(ctx context.Context, at time.Time) error {
	if remaining := time.Until(at); remaining > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(remaining):
		}
	}
	return nil
}

func waitRetry(ctx context.Context, c *config.Config, name string) error {
	b, err := secret.File(retryPath(c, name), true)
	var deadline time.Time
	if err == nil {
		if deadline, err = time.Parse(time.RFC3339Nano, string(b)); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	// The adapter-wide write can fail while the outbox rename succeeds.
	// An older incident may sort ahead of that entry after promotion, so
	// consider all reservations before dispatching anything on this adapter.
	entries, err := os.ReadDir(filepath.Join(c.Runtime.State, "outbox", name))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		_, at, err := queuedDeadline(entry.Name())
		if err != nil {
			return err
		}
		if at.After(deadline) {
			deadline = at
		}
	}
	return waitUntil(ctx, deadline)
}

func queuedDeadline(file string) (string, time.Time, error) {
	base, stamp, marked := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".json"), ".retry-")
	if !marked {
		return base, time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return base, at, err
}

func (a *App) sendQueued(ctx context.Context, c *config.Config, v config.Integration, name, file string, ev queuedEvent) (string, error) {
	base, at, err := queuedDeadline(file)
	if err != nil {
		return file, err
	}
	if at.After(ev.RetryAt) {
		ev.RetryAt = at
	}
	if err := waitUntil(ctx, ev.RetryAt); err != nil {
		return file, err
	}
	if !slices.Contains(v.Events, ev.Kind) {
		return file, nil
	}
	base = filepath.Join(filepath.Dir(file), base)
	marker := func(at time.Time) string { return base + ".retry-" + at.UTC().Format(time.RFC3339Nano) + ".json" }
	// Reserve a bounded cooldown before dispatch. If the volume goes
	// read-only during the request or we crash, this covers the 10s HTTP
	// timeout plus the maximum local backoff without wedging the queue.
	pending := marker(time.Now().Add(5*time.Minute + 10*time.Second))
	if err := moveQueued(file, pending); err != nil {
		return file, err
	}
	e := a.send(ctx, c, v, ev.Event)
	if e == nil {
		return pending, nil
	}
	next := base + ".json"
	if deadline := saveRetry(c, name, e); !deadline.IsZero() {
		next = marker(deadline)
	}
	if err := moveQueued(pending, next); err != nil {
		slog.Warn("could not finalize delivery cooldown", "integration", name)
	}
	return pending, e
}

// ReadDir sorts the FIFO filenames and treats the whole directory path
// literally, including any brackets or wildcard characters in runtime.state.
func nextQueued(dir string) (string, error) {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if file.Type().IsRegular() && strings.HasSuffix(file.Name(), ".json") {
			return filepath.Join(dir, file.Name()), nil
		}
	}
	return "", nil
}

// A failed recovery export ends startup before the normal workers run. Give
// alert subscribers one bounded chance to drain, without signaling liveness.
func (a *App) flushStartup(ctx context.Context, c *config.Config) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	for name, v := range c.Integrations {
		if slices.Contains(v.Events, "recovery_failed") || slices.Contains(v.Events, "cleanup_failed") {
			workers.Go(func() { a.deliveryLoop(ctx, name, true) })
		}
	}
	workers.Wait()
}

func (a *App) deliver(ctx context.Context, name string) {
	a.deliveryLoop(ctx, name, false)
}

func (a *App) deliveryLoop(ctx context.Context, name string, drain bool) {
	delay := time.Second
	for ctx.Err() == nil {
		c := a.Config()
		v, ok := c.Integrations[name]
		if !ok || drain && v.Heartbeat != nil {
			return
		}
		e := waitRetry(ctx, c, name)
		wait := time.Second
		if e == nil && v.Heartbeat != nil {
			e = a.send(ctx, c, v, event.Event{})
			saveRetry(c, name, e)
			wait, _ = time.ParseDuration(v.Heartbeat.Every)
		} else if e == nil {
			if err := a.promoteIncident(c, name); err != nil {
				slog.Warn("could not restore pending incident", "integration", name)
			}
			dir := filepath.Join(c.Runtime.State, "outbox", name)
			var file string
			file, e = nextQueued(dir)
			if drain && file == "" && e == nil {
				return
			}
			if file != "" {
				var ev queuedEvent
				var b []byte
				b, e = secret.File(file, true)
				if e == nil {
					e = json.Unmarshal(b, &ev)
				}
				if e == nil {
					file, e = a.sendQueued(ctx, c, v, name, file, ev)
				}
				if e == nil {
					e = os.Remove(file)
					wait = 10 * time.Millisecond
				}
			}
		}
		if e != nil {
			if errors.Is(e, ctx.Err()) {
				return
			}
			a.metrics.add("safe_integration_errors_total", name, 1)
			slog.Warn("delivery failed", "integration", name)
			if drain {
				return
			}
			// Spread simultaneous retries even at the cap. Provider deadlines are floors.
			wait = delay*3/4 + rand.N(delay/4)
			if rejection, ok := errors.AsType[*webhook.Rejection](e); ok {
				wait = max(wait, rejection.RetryAfter)
			}
			delay = min(5*time.Minute, delay*2)
		} else {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
