package bucket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"time"

	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// Only Capture can signal a safe restart. Never infer one from a sink error,
// even if the destination also returned an HTTP precondition failure.
type interrupted struct{ error }

func (e interrupted) Unwrap() error { return e.error }

// Interrupted reports the same source errors that allow RetryScan to restart.
func Interrupted(err error) bool {
	_, ok := err.(interrupted)
	return ok
}

func objectError(err error) error {
	if res, ok := errors.AsType[*smithyhttp.ResponseError](err); ok {
		switch res.HTTPStatusCode() {
		case http.StatusNotFound, http.StatusPreconditionFailed:
			return interrupted{err}
		}
	}
	return err
}

// RetryScan runs a complete scan per attempt. The caller must start a fresh
// manifest or upload stream each time and discard all partial attempts.
func RetryScan(ctx context.Context, retries int, scan func() error) error {
	return RetryStream(ctx, retries, func(bool) error { return scan() })
}

// RetryStream tells the sender whether an interrupted scan can be retried
// so the receiver can distinguish a partial attempt from a terminal failure.
func RetryStream(ctx context.Context, retries int, scan func(mayRetry bool) error) error {
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		mayRetry := i < retries
		err := scan(mayRetry)
		if !mayRetry || !Interrupted(err) {
			return err
		}
		delay := 100 * time.Millisecond << min(i, 5)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay + rand.N(delay)):
		}
	}
}

// Preserve a failure even if io.ReadFull or io.CopyN consumed the last
// payload byte with the error and the sink consequently returned success.
type objectBody struct {
	r    io.Reader
	left int64
	err  error
}

func (b *objectBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if err == io.EOF && b.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && err != io.EOF {
		b.err = fmt.Errorf("read S3 object: %w", err)
		return n, b.err
	}
	return n, err
}
