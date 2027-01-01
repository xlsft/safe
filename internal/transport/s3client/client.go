// Package s3client resolves profiles and provides prefix-scoped S3 listing.
package s3client

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	"net/url"
	"strings"
	"time"
)

const MaxParts = 10_000
const MaxObjectSize int64 = MaxParts * (5 << 30)

type retryKey struct{}

func WithRetries(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, retryKey{}, n)
}

type Client struct {
	API    *s3.Client
	Config config.S3
	Wait   func(context.Context, int) error
}

func New(ctx context.Context, s config.S3, res secret.Resolver) (*Client, error) {
	opts := []func(*awscfg.LoadOptions) error{awscfg.WithSharedConfigProfile(s.Profile)}
	if n, ok := ctx.Value(retryKey{}).(int); ok {
		opts = append(opts, awscfg.WithRetryMaxAttempts(n+1))
	}
	var provider aws.CredentialsProvider
	if s.Credentials != (config.Secret{}) {
		b, e := res(s.Credentials)
		if e != nil {
			return nil, e
		}
		var v struct {
			ID    string `json:"access_key_id"`
			Key   string `json:"secret_access_key"`
			Token string `json:"session_token"`
		}
		if json.Unmarshal(b, &v) != nil || v.ID == "" || v.Key == "" {
			return nil, errors.New("invalid S3 credentials")
		}
		provider = credentials.NewStaticCredentialsProvider(v.ID, v.Key, v.Token)
		opts = append(opts, awscfg.WithCredentialsProvider(provider))
	}
	cfg, e := awscfg.LoadDefaultConfig(ctx, opts...)
	if e != nil {
		return nil, e
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("missing region in profile %s", s.Profile)
	}
	return &Client{API: s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true }), Config: s}, nil
}
func (c *Client) Charge(ctx context.Context, n int) error {
	if c.Wait != nil {
		return c.Wait(ctx, n)
	}
	return ctx.Err()
}
func (c *Client) Key(k string) *string { return aws.String(c.Config.Prefix + k) }

// KeySet detects duplicate objects without retaining variable-length keys or
// relying on providers to list them in lexicographic order.
type KeySet map[[sha256.Size]byte]struct{}

func (seen KeySet) Add(key string) error {
	id := sha256.Sum256([]byte(key))
	if _, ok := seen[id]; ok {
		return errors.New("duplicate S3 key")
	}
	seen[id] = struct{}{}
	return nil
}

// ProbeList validates a single listing page under the configured prefix.
func (c *Client) ProbeList(ctx context.Context) error {
	return c.list(ctx, "", true, nil)
}

func (c *Client) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	return c.list(ctx, prefix, false, fn)
}

func (c *Client) list(ctx context.Context, prefix string, probe bool, fn func(string, time.Time) error) error {
	input := &s3.ListObjectsV2Input{
		Bucket: &c.Config.Bucket, Prefix: c.Key(prefix), EncodingType: types.EncodingTypeUrl,
	}
	if probe {
		input.MaxKeys = aws.Int32(1)
	}
	p := s3.NewListObjectsV2Paginator(c.API, input)
	tokens := make(map[string]bool)
	keys := make(KeySet)
	var requested string
	for p.HasMorePages() {
		v, e := p.NextPage(ctx)
		if e != nil {
			return e
		}
		// The SDK can decode an empty HTTP 200 or an HTML proxy response as
		// a zero-valued page. An empty listing needs an explicit result.
		if len(v.Contents) == 0 && v.IsTruncated == nil && v.KeyCount == nil {
			return errors.New("incomplete S3 listing: missing page result")
		}
		// No delimiter was requested. Every returned key must be in Contents.
		if len(v.CommonPrefixes) != 0 || v.KeyCount != nil && int(*v.KeyCount) != len(v.Contents) {
			return errors.New("inconsistent S3 listing: unexpected prefixes or key count")
		}
		// Some providers omit the echo. When present it must match the
		// opaque token sent by the paginator, even with URL-encoded keys.
		if v.ContinuationToken != nil && *v.ContinuationToken != requested {
			return errors.New("inconsistent S3 listing: unexpected continuation token")
		}
		token := aws.ToString(v.NextContinuationToken)
		if aws.ToBool(v.IsTruncated) {
			if token == "" || tokens[token] {
				return errors.New("incomplete S3 listing: missing or repeated continuation token")
			}
			tokens[token] = true
			requested = token
		} else if token != "" {
			return errors.New("inconsistent S3 listing: continuation token on final page")
		}
		if v.EncodingType != "" && v.EncodingType != types.EncodingTypeUrl {
			return errors.New("unsupported S3 listing encoding")
		}
		for i, o := range v.Contents {
			key := aws.ToString(o.Key)
			// Some providers return raw keys. Only decode advertised URL
			// encoding, preserving literal plus signs and opaque page tokens.
			if v.EncodingType == types.EncodingTypeUrl {
				key, e = url.PathUnescape(key)
				if e != nil {
					return errors.New("invalid URL encoding in S3 key")
				}
				v.Contents[i].Key = &key
			}
			if key == "" || !strings.HasPrefix(key, c.Config.Prefix+prefix) {
				return errors.New("unexpected S3 key")
			}
			if e = keys.Add(key); e != nil {
				return e
			}
		}
		if probe {
			return nil
		}
		for _, o := range v.Contents {
			if e = fn(strings.TrimPrefix(*o.Key, c.Config.Prefix), aws.ToTime(o.LastModified)); e != nil {
				return e
			}
		}
	}
	return nil
}
