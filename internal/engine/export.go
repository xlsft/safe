package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

// Omissions counts non-directory entries excluded from the selected archive.
type Omissions struct {
	Symlinks, Hardlinks, Special int64
}

// Export pins an immutable snapshot until Close. It never stages an archive.
type Export struct {
	repo     *repo.Repo
	Snapshot repo.Snapshot
	Path     string
	Size     int64
	Omitted  Omissions
	release  func()
	once     sync.Once
}

func (x *Export) Close() { x.once.Do(x.release) }
func (a *App) Export(ctx context.Context, ref, sub string) (*Export, error) {
	c := a.Config()
	src, _, e := repo.Split(ref)
	if e != nil {
		return nil, e
	}
	s, ok := lookupSource(c, src)
	if !ok {
		return nil, repo.ErrMissing
	}
	if sub != "" && (!strings.HasPrefix(sub, "/") || sub != path.Clean(sub) || sub == "/") {
		return nil, errors.New("invalid subtree")
	}
	done, e := lockStore(c, s.To, false)
	if e != nil {
		return nil, e
	}
	r, v, e := a.lookup(ctx, c, s.To, ref)
	if e != nil {
		done()
		return nil, e
	}
	x := &Export{repo: r, Snapshot: v, Path: sub, release: done}
	n, e := x.stream(ctx, nil, 0, 0)
	if e != nil {
		done()
		return nil, e
	}
	x.Size = n
	return x, nil
}

var errRangeComplete = errors.New("range complete")

func (x *Export) WriteRange(ctx context.Context, w io.Writer, start, length int64) error {
	if w == nil || start < 0 || length <= 0 || start >= x.Size || length > x.Size-start {
		return errors.New("invalid range")
	}
	_, e := x.stream(ctx, w, start, start+length)
	if e == errRangeComplete {
		return nil
	}
	return e
}
func (x *Export) stream(ctx context.Context, w io.Writer, start, end int64) (int64, error) {
	var offset, index int64
	emit := func(r io.Reader, n int64) error {
		base := offset
		offset += n
		if w == nil {
			// Preparation must read every selected block. Each skips unread payloads.
			_, e := io.CopyN(io.Discard, r, n)
			return e
		}
		if offset <= start {
			return nil
		}
		skip := max(int64(0), start-base)
		if skip > 0 {
			if e := repo.Skip(r, skip); e != nil {
				return e
			}
		}
		_, e := io.CopyN(w, r, min(offset, end)-base-skip)
		// Stop inside the visitor, before Each skips unread blocks or
		// requests the next manifest page. Preparation still walks it all.
		if e == nil && offset >= end {
			return errRangeComplete
		}
		return e
	}
	zeros := make([]byte, 1024)
	record := func(name string, size int64, rd io.Reader) error {
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
			return errors.New("unsafe archive path")
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if e := tw.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0600, ModTime: time.Unix(0, 0), Format: tar.FormatPAX}); e != nil {
			return e
		}
		if e := emit(&buf, int64(buf.Len())); e != nil {
			return e
		}
		if e := emit(rd, size); e != nil {
			return e
		}
		return emit(bytes.NewReader(zeros), (512-size%512)%512)
	}
	e := x.repo.Each(ctx, x.Snapshot, func(v repo.Entry, rd io.Reader) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		name := string(v.Path)
		if x.Path != "" && !config.Inside("/"+name, x.Path) {
			return nil
		}
		switch v.Kind {
		case "file":
			index++
			return record(name, v.Size, rd)
		case "object":
			index++
			stem := fmt.Sprintf("objects/%012d", index)
			meta, e := json.Marshal(v)
			if e != nil {
				return e
			}
			if e = record(stem+".json", int64(len(meta)), bytes.NewReader(meta)); e != nil {
				return e
			}
			return record(stem+".bin", v.Size, rd)
		case "dir":
			return nil
		}
		if w == nil {
			switch v.Kind {
			case "symlink":
				x.Omitted.Symlinks++
			case "hardlink":
				x.Omitted.Hardlinks++
			default:
				x.Omitted.Special++
			}
		}
		return nil
	})
	if e != nil {
		return 0, e
	}
	if index == 0 {
		return 0, errors.New("no regular files or objects selected")
	}
	e = emit(bytes.NewReader(zeros), 1024)
	return offset, e
}
