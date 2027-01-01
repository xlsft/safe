// Package bucket captures objects with pinned versions or conditional reads.
package bucket

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport"
	"github.com/xlsft/safe/internal/transport/s3client"
	"io"
	"time"
)

func Capture(ctx context.Context, c *s3client.Client, add func(repo.Entry, io.Reader) error) error {
	return c.Walk(ctx, "", func(tail string, _ time.Time) error {
		k := *c.Key(tail)
		if !c.Config.Select(k) {
			return nil
		}
		v, e := c.API.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.Config.Bucket, Key: &k})
		if e != nil {
			return objectError(e)
		}
		if aws.ToInt64(v.ContentLength) > s3client.MaxObjectSize {
			return errors.New("source object exceeds S3 multipart restore limit")
		}
		if aws.ToInt32(v.MissingMeta) != 0 {
			return errors.New("incomplete S3 metadata in HeadObject")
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
			return objectError(e)
		}
		defer o.Body.Close()
		if aws.ToInt32(o.MissingMeta) != 0 {
			return errors.New("incomplete S3 metadata in GetObject")
		}
		if o.ContentLength == nil {
			return errors.New("missing source object length")
		}
		if *o.ContentLength != aws.ToInt64(v.ContentLength) {
			return interrupted{errors.New("source changed during capture")}
		}
		headers := map[string]string{}
		for key, p := range map[string]*string{
			"type": o.ContentType, "disposition": o.ContentDisposition,
			"encoding": o.ContentEncoding, "language": o.ContentLanguage,
			"cache": o.CacheControl, "expires": o.ExpiresString,
			"redirect": o.WebsiteRedirectLocation,
		} {
			if p != nil {
				headers[key] = *p
			}
		}
		body := &objectBody{r: o.Body, left: *o.ContentLength}
		entry := repo.Entry{
			Kind: "object", Path: []byte(k), Size: *o.ContentLength,
			Version: aws.ToString(o.VersionId), Headers: headers, Metadata: o.Metadata,
			Modified: aws.ToTime(o.LastModified).UnixNano(),
		}
		e = add(entry, transport.Throttled{Ctx: ctx, R: body, Wait: c.Wait})
		if e != nil {
			if body.err != nil && errors.Is(e, body.err) {
				return interrupted{e}
			}
			return e
		}
		var b [1]byte
		n, e := body.Read(b[:])
		if body.err != nil {
			return interrupted{body.err}
		}
		if n != 0 || e != io.EOF {
			return errors.New("incomplete source object")
		}
		return nil
	})
}
