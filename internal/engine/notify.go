package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		dir := filepath.Join(c.Runtime.State, "outbox", name)
		b, _ := json.Marshal(v)
		path := filepath.Join(dir, fmt.Sprintf("%020d-%s.json", v.At.UnixNano(), v.ID))
		files, _ := os.ReadDir(dir)
		if len(files) >= 256 || local.CheckDisk(c) != nil || local.Write(c, path, b, true) != nil {
			a.metrics.add("safe_integration_dropped_total", name, 1)
			slog.Warn("delivery queue full or unavailable", "integration", name)
		}
	}
}
func (a *App) send(ctx context.Context, c *config.Config, v config.Integration, ev event.Event) error {
	resolve := a.resolver(c)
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

// Existing outbox files contain a bare event. Keep the provider deadline
// alongside it locally and pass only the event to the integration.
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

func (a *App) sendQueued(ctx context.Context, c *config.Config, v config.Integration, name, file string, ev queuedEvent) (string, error) {
	base, stamp, marked := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".json"), ".retry-")
	if marked {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return file, err
		}
		if at.After(ev.RetryAt) {
			ev.RetryAt = at
		}
	}
	if remaining := time.Until(ev.RetryAt); remaining > 0 {
		select {
		case <-ctx.Done():
			return file, ctx.Err()
		case <-time.After(remaining):
		}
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
	if rejection, ok := errors.AsType[*webhook.Rejection](e); ok && rejection.RetryAfter > 0 {
		ev.RetryAt = time.Now().UTC().Add(rejection.RetryAfter)
		data, err := json.Marshal(ev)
		if err == nil {
			err = local.Write(c, pending, data, false)
		}
		if err != nil {
			next = marker(ev.RetryAt)
		}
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

func (a *App) deliver(ctx context.Context, name string) {
	delay := time.Second
	for ctx.Err() == nil {
		c := a.Config()
		v, ok := c.Integrations[name]
		if !ok {
			return
		}
		var e error
		wait := time.Second
		if v.Heartbeat != nil {
			e = a.send(ctx, c, v, event.Event{})
			wait, _ = time.ParseDuration(v.Heartbeat.Every)
		} else {
			dir := filepath.Join(c.Runtime.State, "outbox", name)
			var file string
			file, e = nextQueued(dir)
			if file != "" {
				var ev queuedEvent
				var b []byte
				b, e = secret.File(file, true)
				if e == nil {
					e = json.Unmarshal(b, &ev)
				}
				if e == nil && slices.Contains(v.Events, ev.Kind) {
					file, e = a.sendQueued(ctx, c, v, name, file, ev)
					if e != nil && e == ctx.Err() {
						return // interrupted during a persisted cooldown
					}
				}
				if e == nil {
					e = os.Remove(file)
					wait = 10 * time.Millisecond
				}
			}
		}
		if e != nil {
			a.metrics.add("safe_integration_errors_total", name, 1)
			slog.Warn("delivery failed", "integration", name)
			wait = delay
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
