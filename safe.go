// Package safe exposes the same engine used by the Safe CLI.
package safe

import (
	"context"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/network"
	"github.com/xlsft/safe/internal/repository"
)

type App = engine.App
type Options = engine.Options
type Snapshot = repository.Snapshot
type Plan = engine.Plan

var ErrHeld = engine.ErrHeld

func Open(ctx context.Context, c *config.Config, opts Options) (*App, error) {
	if c != nil && c.Node != nil && c.Node.Parent != "" && opts.Forward == nil {
		opts.Forward = network.Sender(c.Clone())
	}
	return engine.Open(ctx, c, opts)
}

// Serve starts the scheduler and all locally configured listeners.
func Serve(ctx context.Context, a *App) error { return network.Serve(ctx, a) }
