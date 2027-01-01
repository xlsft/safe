package repository

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
)

// MaxEntryMetadata bounds one JSON entry on the wire and in the manifest.
// Large entries get their own page. Leave room for the item and page wrappers
// without increasing the v1 page size.
const MaxEntryMetadata = 7 << 20

// Paths are raw bytes to preserve non-UTF8 Linux names. Keys from S3 are opaque.
type Entry struct {
	Path     []byte
	Kind     string
	Size     int64
	Mode     uint32
	UID, GID int
	Modified int64
	Link     []byte       `json:",omitempty"`
	Attrs    Attributes   `json:",omitempty"`
	Headers  HeaderValues `json:",omitempty"`
	Metadata HeaderValues `json:",omitempty"`
	Version  string       `json:",omitempty"`

	// Only the root entry carries selected Linux mount boundaries.
	Mounts [][]byte `json:",omitempty"`

	// Darwin stores native ACLs separately from extended attributes.
	DarwinACL []byte `json:",omitempty"`
}
type Root struct {
	Prefix                         string
	Version                        int
	Source, Run, Kind, Selection   string
	Started                        time.Time
	BlockSize                      int
	Count, Bytes, Uploaded, Reused int64
	First                          string
}
type Item struct {
	Entry *Entry `json:",omitempty"`
	Block *Block `json:",omitempty"`
}
type page struct {
	Items []Item
	Next  string
}
type Writer struct {
	deletions map[string]string
	r         *Repo
	ctx       context.Context
	root      Root
	buf       []byte
	pending   []Item
	size      int
	pageID    string
	links     map[[sha256.Size]byte]int64
}

func (r *Repo) Begin(ctx context.Context, source, kind, selection, run string) *Writer {
	n := int(config.Bytes(r.Config.Repository.Block))
	return &Writer{r: r, ctx: ctx, root: Root{Version: 1, Source: source, Kind: kind, Selection: selection, Run: run, Started: time.Now().UTC(), BlockSize: n}, buf: make([]byte, n), pageID: Nonce()}
}
func (w *Writer) flush(next string) error {
	data, e := json.Marshal(page{w.pending, next})
	if e != nil {
		return e
	}
	if len(data) > maxMeta {
		return errors.New("manifest page too large")
	}
	if w.root.First == "" {
		w.root.First = w.pageID
	}
	key := w.r.scope(w.root.Source) + "manifests/" + w.pageID
	if e = w.r.put(w.ctx, key, data); e != nil {
		return e
	}
	w.pageID = next
	w.pending = nil
	w.size = 0
	return nil
}
func (w *Writer) add(i Item) error {
	raw, e := json.Marshal(i)
	if e != nil {
		return e
	}
	// The stream carries the entry without the manifest item wrapper.
	if len(raw) > MaxEntryMetadata+len(`{"Entry":}`) {
		return fmt.Errorf("entry metadata exceeds %d bytes", MaxEntryMetadata)
	}
	if w.size > 0 && w.size+len(raw) > 512<<10 {
		if e = w.flush(Nonce()); e != nil {
			return e
		}
	}
	w.size += len(raw) + 1
	w.pending = append(w.pending, i)
	return nil
}
func (w *Writer) Add(entry Entry, reader io.Reader) error {
	if e := w.ctx.Err(); e != nil {
		return e
	}
	if entry.Size < 0 || entry.Size > math.MaxInt64-w.root.Bytes || w.pageID == "" || len(w.buf) == 0 {
		return errors.New("invalid entry or closed writer")
	}
	if e := w.add(Item{Entry: &entry}); e != nil {
		return fmt.Errorf("add %.4096q: %w", entry.Path, e)
	}
	if entry.Kind == "hardlink" {
		// Keep one fixed-size key per distinct target, regardless of path
		// length or alias count. Older senders need only provide Link.
		if w.links == nil {
			w.links = make(map[[sha256.Size]byte]int64)
		}
		w.links[linkKey(entry.Link, fs.FileMode(entry.Mode)&fs.ModeSymlink != 0)]++
	}
	w.root.Count++
	w.root.Bytes += entry.Size
	for n := entry.Size; n > 0; {
		if e := w.ctx.Err(); e != nil {
			return e
		}
		b := w.buf[:min(int64(len(w.buf)), n)]
		if _, e := io.ReadFull(reader, b); e != nil {
			return fmt.Errorf("source truncated: %w", e)
		}
		if w.deletions == nil {
			if e := w.loadDeletions(); e != nil {
				return e
			}
		}
		ref, stored, e := w.r.writeBlock(w.ctx, w.root.Source, b, w.deletions)
		if e != nil {
			return e
		}
		if stored == 0 {
			w.root.Reused += int64(len(b))
		}
		w.root.Uploaded += int64(stored)
		if e = w.add(Item{Block: &ref}); e != nil {
			return e
		}
		n -= int64(len(b))
	}
	return nil
}

type Snapshot struct {
	Baseline string `json:",omitempty"`
	ID       string
	Root
	Completed time.Time
	Reason    string `json:",omitempty"`
	Tag       string `json:",omitempty"`
	// Keep per-path accounting outside the hashed v1 root. Bytes still
	// describes the payload that readers must consume and verify.
	LogicalBytes int64 `json:",omitempty"`
	// Replays and probes pair an approval with its original hold. This
	// timestamp is derived from history, never added to stored receipts.
	HeldAt time.Time `json:",omitzero"`
}

// Covered returns the last occurrence covered by a run's receipt.
func (s Snapshot) Covered() time.Time {
	if !s.HeldAt.IsZero() && s.HeldAt.Before(s.Completed) {
		return s.HeldAt
	}
	return s.Completed
}

// LogicalSize falls back to the payload size for receipts predating LogicalBytes.
func (s Snapshot) LogicalSize() int64 {
	return max(s.LogicalBytes, s.Bytes)
}

func (w *Writer) Finish() (Snapshot, error) {
	if w.pageID == "" {
		return Snapshot{}, errors.New("writer closed")
	}
	if e := w.flush(""); e != nil {
		return Snapshot{}, e
	}
	w.buf = nil
	b, e := json.Marshal(w.root)
	if e != nil {
		return Snapshot{}, e
	}
	s := Snapshot{ID: hash(b), Root: w.root}
	if e = w.r.put(w.ctx, w.r.scope(s.Source)+"manifests/"+s.ID, b); e != nil {
		return Snapshot{}, e
	}
	s.LogicalBytes = s.Bytes
	if len(w.links) > 0 {
		e = w.countLinks(&s)
		w.links = nil
		if e != nil {
			return Snapshot{}, e
		}
	}
	return s, nil
}

// A hard link to a symlink must resolve to the symlink inode itself.
// NUL cannot occur in a Unix path, so the two keys stay distinct.
func linkKey(path []byte, symlink bool) [sha256.Size]byte {
	if symlink {
		path = append([]byte{0}, path...)
	}
	return sha256.Sum256(path)
}

// Resolve all targets in one pass over manifest metadata. Each skips payloads.
func (w *Writer) countLinks(s *Snapshot) error {
	err := w.r.Each(w.ctx, *s, func(v Entry, _ io.Reader) error {
		if v.Kind != "file" && v.Kind != "symlink" {
			return nil
		}
		key := linkKey(v.Path, v.Kind == "symlink")
		n := w.links[key]
		if n == 0 {
			return nil
		}
		if v.Size > (math.MaxInt64-s.LogicalBytes)/n {
			return ErrCorrupt
		}
		s.LogicalBytes += n * v.Size
		delete(w.links, key)
		return nil
	})
	if err != nil {
		return err
	}
	if len(w.links) != 0 {
		return ErrCorrupt
	}
	return nil
}

func (r *Repo) ValidateRoot(ctx context.Context, s Snapshot) error {
	if !validHash(s.ID) || !cleanKey(s.Source) || !cleanKey(s.Run) {
		return ErrCorrupt
	}
	b, e := r.get(ctx, r.scope(s.Source)+"manifests/"+s.ID, maxMeta)
	if e != nil {
		return e
	}
	return validateRootBytes(s, b)
}

func validateRootBytes(s Snapshot, b []byte) error {
	expected, e := json.Marshal(s.Root)
	if e != nil || s.Version != 1 || hash(b) != s.ID || !bytes.Equal(b, expected) || s.First == "" || s.BlockSize <= 0 || s.BlockSize > maxBlock {
		return ErrCorrupt
	}
	return nil
}

type Iterator struct {
	ctx   context.Context
	r     *Repo
	snap  Snapshot
	items []Item
	next  string
	seen  int64
}

func (r *Repo) Iterator(ctx context.Context, s Snapshot) (*Iterator, error) {
	if e := r.ValidateRoot(ctx, s); e != nil {
		return nil, e
	}
	return &Iterator{ctx: ctx, r: r, snap: s, next: s.First}, nil
}
func (it *Iterator) Next() (Item, error) {
	if e := it.ctx.Err(); e != nil {
		return Item{}, e
	}
	if len(it.items) == 0 {
		if it.next == "" {
			return Item{}, io.EOF
		}
		if !cleanKey(it.next) || len(it.next) != 32 {
			return Item{}, ErrCorrupt
		}
		b, e := it.r.get(it.ctx, it.r.scope(it.snap.Source)+"manifests/"+it.next, maxMeta)
		if e != nil {
			return Item{}, e
		}
		var p page
		if json.Unmarshal(b, &p) != nil {
			return Item{}, ErrCorrupt
		}
		it.next = p.Next
		it.items = p.Items
		if len(it.items) == 0 {
			if it.next == "" && it.snap.Count == 0 {
				return Item{}, io.EOF
			}
			return Item{}, ErrCorrupt
		}
	}
	v := it.items[0]
	it.items = it.items[1:]
	it.seen++
	if it.seen > 2*it.snap.Count+it.snap.Bytes/int64(it.snap.BlockSize)+1 || (v.Entry == nil) == (v.Block == nil) {
		return Item{}, ErrCorrupt
	}
	if v.Block != nil && (!validHash(v.Block.ID) || v.Block.Length <= 0 || v.Block.Length > it.snap.BlockSize) {
		return Item{}, ErrCorrupt
	}
	return v, nil
}

type reader struct {
	it   *Iterator
	left int64
	buf  []byte
}

// next skips a whole block by its validated length, or loads and verifies
// the payload when the caller needs any bytes from it.
func (r *reader) next(skip int64) error {
	i, err := r.it.Next()
	if err != nil || i.Block == nil || int64(i.Block.Length) > r.left {
		return ErrCorrupt
	}
	if n := int64(i.Block.Length); n <= skip {
		r.left -= n
		return nil
	}
	r.buf, err = r.it.r.ReadBlock(r.it.ctx, r.it.snap.Source, *i.Block)
	return err
}

func (r *reader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	if len(r.buf) == 0 {
		if err := r.next(0); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	r.left -= int64(n)
	return n, nil
}

// Skip advances an entry reader without fetching complete skipped blocks.
// Synthetic archive records use ordinary readers and are discarded in memory.
func Skip(rd io.Reader, n int64) error {
	r, ok := rd.(*reader)
	if !ok {
		_, err := io.CopyN(io.Discard, rd, n)
		return err
	}
	if n < 0 || n > r.left {
		return ErrCorrupt
	}
	end := r.left - n
	for r.left > end {
		if len(r.buf) == 0 {
			if err := r.next(r.left - end); err != nil {
				return err
			}
			continue
		}
		discard := min(int64(len(r.buf)), r.left-end)
		r.buf = r.buf[discard:]
		r.left -= discard
	}
	return nil
}

// Each permits metadata-only passes. Unread blocks are skipped without fetching payloads.
func (r *Repo) Each(ctx context.Context, s Snapshot, visit func(Entry, io.Reader) error) error {
	it, e := r.Iterator(ctx, s)
	if e != nil {
		return e
	}
	var count, size int64
	for {
		i, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		v := i.Entry
		if v == nil || v.Size < 0 {
			return ErrCorrupt
		}
		count++
		size += v.Size
		rd := &reader{it: it, left: v.Size}
		if e = visit(*v, rd); e != nil {
			return e
		}
		if e = Skip(rd, rd.left); e != nil {
			return e
		}
	}
	if count != s.Count || size != s.Bytes {
		return ErrCorrupt
	}
	return nil
}
func Split(ref string) (string, string, error) {
	a, b, ok := strings.Cut(ref, "@")
	if !ok || !cleanKey(a) || b == "" {
		return "", "", errors.New("expected source@latest or source@hash")
	}
	return a, b, nil
}
func (w *Writer) SetPrefix(p string) { w.root.Prefix = p }
