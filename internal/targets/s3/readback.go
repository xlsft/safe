package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"sync"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/internal/transport"
)

func (c *Store) verifyRestored(ctx context.Context, key *string, size int64, expected []byte) error {
	obj, err := c.API.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.Config.Bucket, Key: key})
	if err != nil {
		return fmt.Errorf("verify restored S3 object: %w", err)
	}
	actual := sha256.New()
	body := transport.Throttled{Ctx: ctx, R: obj.Body, Wait: c.Wait}
	n, err := io.Copy(actual, io.LimitReader(body, size+1))
	if err = errors.Join(err, obj.Body.Close()); err != nil {
		return fmt.Errorf("verify restored S3 object: %w", err)
	}
	if n != size || !bytes.Equal(actual.Sum(nil), expected) {
		return errors.New("restored S3 object does not match snapshot")
	}
	return nil
}

// hashedPart adds a replayable range to the object digest without buffering
// the part. Signing and retries may rewind the stream. Hash each byte once.
type hashedPart struct {
	mu          sync.Mutex
	source      io.ReadSeeker
	digest      hash.Hash
	pos, hashed int64
}

func (p *hashedPart) Seek(offset int64, whence int) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pos, err := p.source.Seek(offset, whence)
	p.pos = pos
	return pos, err
}

func (p *hashedPart) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, err := p.source.Read(b)
	if p.pos <= p.hashed && p.pos+int64(n) > p.hashed {
		p.digest.Write(b[p.hashed-p.pos : n])
		p.hashed = p.pos + int64(n)
	}
	p.pos += int64(n)
	return n, err
}

func (p *hashedPart) complete(size int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hashed == size
}
