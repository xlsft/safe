package repository

import (
	"io"
	"sync"
)

// NextPart advances the entry and returns an independent, replayable range.
// A retry starts at this part's manifest cursor, even across page boundaries.
func (r *reader) NextPart(n int64) (io.ReadSeeker, error) {
	if n <= 0 || n > r.left {
		return nil, ErrCorrupt
	}
	start := r.clone()
	if err := Skip(r, n); err != nil {
		return nil, err
	}
	return io.NewSectionReader(&partReader{start: start, current: start.clone()}, 0, n), nil
}

func (r *reader) clone() *reader {
	// Iterator pages and decoded block bytes are immutable. Copy only cursors.
	it := *r.it
	return &reader{it: &it, left: r.left, buf: r.buf}
}

type partReader struct {
	mu             sync.Mutex
	start, current *reader
}

func (p *partReader) ReadAt(b []byte, offset int64) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pos := p.start.left - p.current.left
	if offset < pos {
		p.current = p.start.clone()
		pos = 0
	}
	var n int
	err := Skip(p.current, offset-pos)
	if err == nil {
		n, err = io.ReadFull(p.current, b)
	}
	if err != nil {
		// A failed block fetch may already have advanced the iterator.
		p.current = p.start.clone()
	}
	return n, err
}
