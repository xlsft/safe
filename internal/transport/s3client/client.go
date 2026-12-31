// Package s3client resolves profiles and provides prefix-scoped S3 listing.
package s3client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	"strings"
	"time"
)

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
func (c *Client) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	p := s3.NewListObjectsV2Paginator(c.API, &s3.ListObjectsV2Input{Bucket: &c.Config.Bucket, Prefix: c.Key(prefix)})
	seen := make(map[string]bool)
	for p.HasMorePages() {
		v, e := p.NextPage(ctx)
		if e != nil {
			return e
		}
		if aws.ToBool(v.IsTruncated) {
			token := aws.ToString(v.NextContinuationToken)
			if token == "" || seen[token] {
				return errors.New("incomplete S3 listing: missing or repeated continuation token")
			}
			seen[token] = true
		}
		for _, o := range v.Contents {
			k, ok := strings.CutPrefix(aws.ToString(o.Key), c.Config.Prefix)
			if !ok || !strings.HasPrefix(k, prefix) {
				return errors.New("unexpected S3 key")
			}
			if e = fn(k, aws.ToTime(o.LastModified)); e != nil {
				return e
			}
		}
	}
	return nil
}
