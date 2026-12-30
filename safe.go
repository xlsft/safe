// Package safe exposes the same engine used by the Safe CLI.
package safe

import (
	"context"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	"github.com/xlsft/safe/internal/repository"
)

type App = engine.App
type Options = engine.Options
type Snapshot = repository.Snapshot
type Plan = engine.Plan

var ErrHeld = engine.ErrHeld

func Open(ctx context.Context, c *config.Config, opts Options) (*App, error) {
	return engine.Open(ctx, c, opts)
}
