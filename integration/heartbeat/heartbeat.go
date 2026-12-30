// Package heartbeat reports scheduler liveness to an independent HTTPS monitor.
package heartbeat

import (
	"context"
	"github.com/xlsft/safe/integration/webhook"
	"strings"
)

func Ping(ctx context.Context, endpoint string) error {
	return webhook.Post(ctx, strings.TrimSpace(endpoint), "", nil)
}
