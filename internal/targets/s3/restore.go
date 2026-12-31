package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"io"
	"strings"
	"time"
)

func (c *Store) Restore(ctx context.Context, entry repo.Entry, reader io.Reader, sourcePrefix string) (err error) {
	tail, ok := strings.CutPrefix(string(entry.Path), sourcePrefix)
	if !ok || entry.Kind != "object" {
		return repo.ErrCorrupt
	}
	k := c.Key(tail)
	h := func(s string) *string {
		v, ok := entry.Headers[s]
		if !ok {
			return nil
		}
		return &v
	}
	in := &s3.PutObjectInput{
		Bucket: &c.Config.Bucket, Key: k, Metadata: entry.Metadata,
		ContentType: h("type"), ContentDisposition: h("disposition"),
		ContentEncoding: h("encoding"), ContentLanguage: h("language"),
		CacheControl: h("cache"), WebsiteRedirectLocation: h("redirect"),
		IfNoneMatch: aws.String("*"),
	}
	// The SDK's time.Time field cannot represent non-date Expires values such as "0".
	var opts []func(*s3.Options)
	if expires := h("expires"); expires != nil {
		opts = append(opts, s3.WithAPIOptions(smithyhttp.SetHeaderValue("Expires", *expires)))
	}
	const part = 8 << 20
	if entry.Size <= part {
		b, e := secret.Read(reader, part)
		if e != nil {
			return e
		}
		in.Body = bytes.NewReader(b)
		_, e = c.API.PutObject(ctx, in, opts...)
		return e
	}
	if entry.Size > 10000*int64(part) {
		return errors.New("object exceeds multipart restore limit")
	}
	m, e := c.API.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: in.Bucket, Key: k, Metadata: in.Metadata,
		ContentType: in.ContentType, ContentDisposition: in.ContentDisposition,
		ContentEncoding: in.ContentEncoding, ContentLanguage: in.ContentLanguage,
		CacheControl: in.CacheControl, WebsiteRedirectLocation: in.WebsiteRedirectLocation,
	}, opts...)
	if e != nil {
		return e
	}
	done := false
	defer func() {
		if !done {
			stop, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_, abortErr := c.API.AbortMultipartUpload(stop, &s3.AbortMultipartUploadInput{Bucket: in.Bucket, Key: k, UploadId: m.UploadId})
			if abortErr != nil {
				err = errors.Join(err, fmt.Errorf("failed to abort S3 multipart upload %q: %w", aws.ToString(m.UploadId), abortErr))
			}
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
