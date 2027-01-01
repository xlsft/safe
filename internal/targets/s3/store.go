// Package s3 implements the encrypted repository target and bucket restore destination.
package s3

import (
	"bytes"
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/transport"
	"github.com/xlsft/safe/internal/transport/s3client"
	"strings"
)

type Store struct{ *s3client.Client }

func New(ctx context.Context, s config.S3, res secret.Resolver) (*Store, error) {
	c, e := s3client.New(ctx, s, res)
	if e != nil {
		return nil, e
	}
	return &Store{c}, nil
}
func status(e error) error {
	var x smithy.APIError
	if errors.As(e, &x) {
		switch x.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return repo.ErrMissing
		case "PreconditionFailed", "ConditionalRequestConflict":
			return repo.ErrExists
		}
	}
	return e
}
func (c *Store) Head(ctx context.Context, k string) error {
	_, e := c.API.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.Config.Bucket, Key: c.Key(k)})
	return status(e)
}
func (c *Store) Get(ctx context.Context, k string, limit int64) ([]byte, error) {
	v, e := c.API.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.Config.Bucket, Key: c.Key(k)})
	if e != nil {
		return nil, status(e)
	}
	defer v.Body.Close()
	if n := aws.ToInt64(v.ContentLength); n > limit {
		return nil, repo.ErrCorrupt
	}
	return secret.Read(transport.Throttled{Ctx: ctx, R: v.Body, Wait: c.Wait}, limit)
}
func (c *Store) Create(ctx context.Context, k string, b []byte) error {
	body := &upload{ReadSeeker: bytes.NewReader(b), store: c}
	_, e := c.API.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &c.Config.Bucket, Key: c.Key(k), Body: body, IfNoneMatch: aws.String("*"),
	}, body.limit)
	// A final refusal cannot rule out an earlier attempt still in flight.
	if e != nil && body.attempts > 1 && (strings.Contains(k, "/commits/") || strings.Contains(k, "/holds/") || strings.Contains(k, "/rejected/")) {
		return errors.Join(repo.ErrUnconfirmed, status(e))
	}
	return status(e)
}
func (c *Store) Delete(ctx context.Context, k string) error {
	if !strings.HasPrefix(k, "v1/") {
		return errors.New("invalid deletion prefix")
	}
	// One request per deletion fence. A retry could succeed while an
	// earlier request is still pending at the provider.
	_, e := c.API.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &c.Config.Bucket, Key: c.Key(k)}, func(o *s3.Options) {
		o.Retryer = aws.NopRetryer{}
	})
	return e
}
