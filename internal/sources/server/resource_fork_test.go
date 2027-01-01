package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestResourceForkStream(t *testing.T) {
	const attr = "com.apple.ResourceFork"
	want := bytes.Repeat([]byte{0, 255}, 2<<20)
	entry := repo.Entry{Path: []byte("file"), Kind: "file", Attrs: repo.Attributes{attr: want}}
	var wire bytes.Buffer
	wire.WriteString("SAFE1")
	ok(t, WriteEntry(&wire, entry, nil))
	ok(t, binary.Write(&wire, binary.BigEndian, uint32(0)))
	raw := wire.Bytes()
	var found bool
	ok(t, Receive(bytes.NewReader(raw), false, func(v repo.Entry, _ io.Reader) error {
		found = bytes.Equal(v.Attrs[attr], want)
		return nil
	}))
	if !found {
		t.Fatal("missing or altered resource fork")
	}
	bad(t, Receive(bytes.NewReader(raw[:len(raw)-5]), false, discard))
	wire.Reset()
	wire.WriteString("SAFE1")
	ok(t, binary.Write(&wire, binary.BigEndian, uint32(repo.MaxEntryMetadata+1)))
	if err := Receive(&wire, false, discard); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("oversize frame was read: %v", err)
	}
}

func TestResourceForkAllocationLimit(t *testing.T) {
	const limit = 5 << 20
	const names = "first\x00second\x00"
	for _, which := range []string{"list", "aggregate"} {
		t.Run(which, func(t *testing.T) {
			list := func(_ string, buf []byte) (int, error) {
				if which == "list" {
					if buf != nil {
						t.Fatal("allocated oversized list")
					}
					return limit + 1, nil
				}
				copy(buf, names)
				return len(names), nil
			}
			get := func(_, key string, buf []byte) (int, error) {
				if key == "first" {
					return 1, nil
				}
				if buf != nil {
					t.Fatal("allocated value beyond aggregate limit")
				}
				return limit - len(names), nil
			}
			_, err := readAttrs("archive", list, get)
			if err == nil || !strings.Contains(err.Error(), "archive") {
				t.Fatalf("expected limit error naming file, got %v", err)
			}
		})
	}
}
