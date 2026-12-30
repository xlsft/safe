// Package transport provides rate-limited input shared by SSH and S3.
package transport

import (
	"context"
	"io"
)

type Throttled struct {
	Ctx  context.Context
	R    io.Reader
	Wait func(context.Context, int) error
}

func (t Throttled) Read(p []byte) (int, error) {
	if e := t.Ctx.Err(); e != nil {
		return 0, e
	}
	n, e := t.R.Read(p[:min(len(p), 128<<10)])
	if t.Wait != nil {
		if err := t.Wait(t.Ctx, n); err != nil {
			return 0, err
		}
	}
	return n, e
}
