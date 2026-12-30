// Package bucket provides independent S3 source, repository and restore adapters.
package bucket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"io"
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
func (c *Client) wait(ctx context.Context, n int) error {
	if c.Wait != nil {
		return c.Wait(ctx, n)
	}
	return ctx.Err()
}
func (c *Client) key(k string) *string { return aws.String(c.Config.Prefix + k) }
func (c *Client) Head(ctx context.Context, k string) error {
	_, e := c.API.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.Config.Bucket, Key: c.key(k)})
	return status(e)
}
func (c *Client) Get(ctx context.Context, k string, limit int64) ([]byte, error) {
	v, e := c.API.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.Config.Bucket, Key: c.key(k)})
	if e != nil {
		return nil, status(e)
	}
	defer v.Body.Close()
	if n := aws.ToInt64(v.ContentLength); n > limit {
		return nil, repo.ErrCorrupt
	} else if e = c.wait(ctx, int(n)); e != nil {
		return nil, e
	}
	return secret.Read(v.Body, limit)
}
func (c *Client) Create(ctx context.Context, k string, b []byte) error {
	if e := c.wait(ctx, len(b)); e != nil {
		return e
	}
	_, e := c.API.PutObject(ctx, &s3.PutObjectInput{Bucket: &c.Config.Bucket, Key: c.key(k), Body: bytes.NewReader(b), IfNoneMatch: aws.String("*")})
	return status(e)
}
func (c *Client) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	p := s3.NewListObjectsV2Paginator(c.API, &s3.ListObjectsV2Input{Bucket: &c.Config.Bucket, Prefix: c.key(prefix)})
	for p.HasMorePages() {
		v, e := p.NextPage(ctx)
		if e != nil {
			return e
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
		if aws.ToBool(v.IsTruncated) && v.NextContinuationToken == nil {
			return errors.New("incomplete S3 listing")
		}
	}
	return nil
}
func (c *Client) Delete(ctx context.Context, k string) error {
	if !strings.HasPrefix(k, "v1/") {
		return errors.New("invalid deletion prefix")
	}
	_, e := c.API.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &c.Config.Bucket, Key: c.key(k)})
	return e
}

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
func (c *Client) Capture(ctx context.Context, add func(repo.Entry, io.Reader) error) error {
	return c.Walk(ctx, "", func(tail string, _ time.Time) error {
		k := *c.key(tail)
		if !c.Config.Select(k) {
			return nil
		}
		v, e := c.API.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.Config.Bucket, Key: &k})
		if e != nil {
			return e
		}
		req := &s3.GetObjectInput{Bucket: &c.Config.Bucket, Key: &k}
		if v.VersionId != nil && *v.VersionId != "null" {
			req.VersionId = v.VersionId
		} else if v.ETag != nil {
			req.IfMatch = v.ETag
		} else {
			return errors.New("source has no version or ETag")
		}
		o, e := c.API.GetObject(ctx, req)
		if e != nil {
			return e
		}
		defer o.Body.Close()
		if o.ContentLength == nil || *o.ContentLength != aws.ToInt64(v.ContentLength) {
			return errors.New("source changed during capture")
		}
		headers := map[string]string{}
		for key, p := range map[string]*string{"type": o.ContentType, "disposition": o.ContentDisposition, "encoding": o.ContentEncoding, "language": o.ContentLanguage, "cache": o.CacheControl} {
			if p != nil {
				headers[key] = *p
			}
		}
		e = add(repo.Entry{Kind: "object", Path: []byte(k), Size: *o.ContentLength, Version: aws.ToString(o.VersionId), Headers: headers, Metadata: o.Metadata, Modified: aws.ToTime(o.LastModified).UnixNano()}, Throttled{ctx, o.Body, c.Wait})
		if e != nil {
			return e
		}
		var b [1]byte
		if n, e := o.Body.Read(b[:]); n != 0 || e != io.EOF {
			return errors.New("incomplete source object")
		}
		return nil
	})
}
func (c *Client) Restore(ctx context.Context, entry repo.Entry, reader io.Reader, sourcePrefix string) error {
	tail, ok := strings.CutPrefix(string(entry.Path), sourcePrefix)
	if !ok || entry.Kind != "object" {
		return repo.ErrCorrupt
	}
	k := c.key(tail)
	h := func(s string) *string {
		v, ok := entry.Headers[s]
		if !ok {
			return nil
		}
		return &v
	}
	in := &s3.PutObjectInput{Bucket: &c.Config.Bucket, Key: k, Metadata: entry.Metadata, ContentType: h("type"), ContentDisposition: h("disposition"), ContentEncoding: h("encoding"), ContentLanguage: h("language"), CacheControl: h("cache"), IfNoneMatch: aws.String("*")}
	const part = 8 << 20
	if entry.Size <= part {
		b, e := secret.Read(reader, part)
		if e != nil {
			return e
		}
		in.Body = bytes.NewReader(b)
		_, e = c.API.PutObject(ctx, in)
		return e
	}
	if entry.Size > 10000*int64(part) {
		return errors.New("object exceeds multipart restore limit")
	}
	m, e := c.API.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: in.Bucket, Key: k, Metadata: in.Metadata, ContentType: in.ContentType, ContentDisposition: in.ContentDisposition, ContentEncoding: in.ContentEncoding, ContentLanguage: in.ContentLanguage, CacheControl: in.CacheControl})
	if e != nil {
		return e
	}
	done := false
	defer func() {
		if !done {
			stop, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_, _ = c.API.AbortMultipartUpload(stop, &s3.AbortMultipartUploadInput{Bucket: in.Bucket, Key: k, UploadId: m.UploadId})
		}
	}()
	var parts []types.CompletedPart
	buf := make([]byte, part)
	for left := entry.Size; left > 0; {
		b := buf[:min(left, part)]
		if _, e = io.ReadFull(reader, b); e != nil {
			return e
		}
		pn := int32(len(parts) + 1)
		p, e := c.API.UploadPart(ctx, &s3.UploadPartInput{Bucket: in.Bucket, Key: k, UploadId: m.UploadId, PartNumber: &pn, Body: bytes.NewReader(b)})
		if e != nil {
			return e
		}
		parts = append(parts, types.CompletedPart{ETag: p.ETag, PartNumber: &pn})
		left -= int64(len(b))
	}
	_, e = c.API.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: in.Bucket, Key: k, UploadId: m.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, IfNoneMatch: in.IfNoneMatch})
	done = e == nil
	return e
}
