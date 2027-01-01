package s3

import (
	"context"
	"io"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/xlsft/safe/internal/transport"
)

// upload stays seekable so the SDK can sign and retry the request. Charge
// only payload reads during transmission, excluding checksum passes and framing.
type upload struct {
	io.ReadSeeker
	store    *Store
	sending  io.Reader
	attempts int
	err      error
}

func (u *upload) limit(o *s3.Options) {
	o.Interceptors.AddBeforeTransmit(u)
	o.Interceptors.AddAfterAttempt(u)
}

func (u *upload) BeforeTransmit(ctx context.Context, _ *smithyhttp.InterceptorContext) error {
	if err := u.store.Charge(ctx, 0); err != nil {
		return err
	}
	u.attempts++
	u.sending = transport.Throttled{Ctx: ctx, R: u.ReadSeeker, Wait: func(ctx context.Context, n int) error {
		u.err = u.store.Charge(ctx, n)
		return u.err
	}}
	return nil
}

func (u *upload) Read(p []byte) (int, error) {
	if u.sending == nil {
		return u.ReadSeeker.Read(p)
	}
	return u.sending.Read(p)
}

func (u *upload) AfterAttempt(context.Context, *smithyhttp.InterceptorContext) error {
	u.sending = nil
	// A local limiter failure is not a retryable network write error.
	return u.err
}
