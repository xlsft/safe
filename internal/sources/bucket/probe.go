package bucket

import (
	"context"

	"github.com/xlsft/safe/internal/transport/s3client"
)

// Probe tests the same prefix-scoped list permission as Capture, even for
// empty sources. It never walks additional pages or fetches object contents.
func Probe(ctx context.Context, c *s3client.Client) error {
	return c.ProbeList(ctx)
}
