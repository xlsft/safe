package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/transport/s3client"
	"io"
	"strings"
	"time"
)

// RestoreSnapshot visits manifest metadata first, so even a late invalid
// mapping or a duplicate in a legacy snapshot fails before the first PUT.
func (c *Store) RestoreSnapshot(ctx context.Context, sourcePrefix string, each func(func(repo.Entry, io.Reader) error) error) error {
	keys := make(s3client.KeySet)
	if err := each(func(v repo.Entry, _ io.Reader) error {
		key, err := c.restoreKey(v, sourcePrefix)
		if err != nil {
			return err
		}
		return keys.Add(*key)
	}); err != nil {
		return err
	}
	return each(func(v repo.Entry, rd io.Reader) error {
		return c.Restore(ctx, v, rd, sourcePrefix)
	})
}

func (c *Store) restoreKey(entry repo.Entry, sourcePrefix string) (*string, error) {
	tail, ok := strings.CutPrefix(string(entry.Path), sourcePrefix)
	if !ok || entry.Kind != "object" || len(entry.Path) == 0 {
		return nil, repo.ErrCorrupt
	}
	if entry.Size > s3client.MaxObjectSize {
		return nil, errors.New("object exceeds S3 multipart restore limit")
	}
	key := c.Key(tail)
	if *key == "" {
		return nil, errors.New("an S3 key equals the source prefix and would map to an empty key, choose a non-empty destination prefix")
	}
	if len(*key) > 1024 {
		return nil, errors.New("restored S3 key exceeds 1024 bytes, choose a shorter destination prefix")
	}
	return key, nil
}

func (c *Store) Restore(ctx context.Context, entry repo.Entry, reader io.Reader, sourcePrefix string) (err error) {
	k, err := c.restoreKey(entry, sourcePrefix)
	if err != nil {
		return err
	}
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
	expected := sha256.New()
	const unit int64 = 8 << 20
	if entry.Size <= unit {
		b, e := secret.Read(reader, unit)
		if e != nil {
			return e
		}
		if int64(len(b)) != entry.Size {
			return repo.ErrCorrupt
		}
		expected.Write(b)
		body := &upload{ReadSeeker: bytes.NewReader(b), store: c}
		in.Body = body
		opts = append(opts, body.limit)
		_, e = c.API.PutObject(ctx, in, opts...)
		if e != nil {
			return e
		}
		return c.verifyRestored(ctx, k, entry.Size, expected.Sum(nil))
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
	// Round up to an 8 MiB multiple to align with common block sizes.
	// Buffer ordinary parts. Large parts replay the manifest on SDK retries.
	part := ((entry.Size-1)/(s3client.MaxParts*unit) + 1) * unit
	var buf []byte
	if part == unit {
		buf = make([]byte, unit)
	}
	for left := entry.Size; left > 0; {
		n := min(left, part)
		var body io.ReadSeeker
		if buf != nil {
			if _, e = io.ReadFull(reader, buf[:n]); e != nil {
				return e
			}
			expected.Write(buf[:n])
			body = bytes.NewReader(buf[:n])
		} else if stream, ok := reader.(interface {
			NextPart(int64) (io.ReadSeeker, error)
		}); ok {
			body, e = stream.NextPart(n)
			if e != nil {
				return e
			}
		} else if source, ok := reader.(io.ReaderAt); ok {
			body = io.NewSectionReader(source, entry.Size-left, n)
		} else {
			return errors.New("large S3 restore requires a replayable reader")
		}
		var replay *hashedPart
		if buf == nil {
			replay = &hashedPart{source: body, digest: expected}
			body = replay
		}
		pn := int32(len(parts) + 1)
		partBody := &upload{ReadSeeker: body, store: c}
		p, e := c.API.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: in.Bucket, Key: k, UploadId: m.UploadId, PartNumber: &pn, Body: partBody,
		}, partBody.limit)
		if e != nil {
			return e
		}
		if replay != nil && !replay.complete(n) {
			return io.ErrUnexpectedEOF
		}
		parts = append(parts, types.CompletedPart{ETag: p.ETag, PartNumber: &pn})
		left -= n
	}
	result, e := c.API.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: in.Bucket, Key: k, UploadId: m.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, IfNoneMatch: in.IfNoneMatch})
	if e != nil {
		return e
	}
	if strings.TrimSpace(aws.ToString(result.ETag)) == "" {
		return errors.New("S3 multipart completion missing ETag")
	}
	done = true
	return c.verifyRestored(ctx, k, entry.Size, expected.Sum(nil))
}
