package server

import (
	"bytes"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestRestoreSparseMixedBlocks(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	f, err := os.Create(src + "/data")
	ok(t, err)
	const size = 1 << 20
	for off := int64(0); off < size; off += 32768 {
		_, err := f.WriteAt([]byte{1}, off)
		ok(t, err)
	}
	ok(t, f.Truncate(size))
	ok(t, f.Close())

	// Mix holes and consecutive data blocks, ending in a partial block.
	mixed := make([]byte, 32768+71)
	mixed[4096], mixed[8192], mixed[24576], mixed[len(mixed)-1] = 1, 2, 3, 4
	ok(t, os.WriteFile(src+"/mixed", mixed, 0600))
	ok(t, Restore(t.Context(), dest, func(s Sink) error {
		return Capture(t.Context(), config.Server{Root: src}, s)
	}))
	for _, name := range []string{"/data", "/mixed"} {
		want, err := os.ReadFile(src + name)
		ok(t, err)
		got, err := os.ReadFile(dest + name)
		ok(t, err)
		if !bytes.Equal(want, got) {
			t.Fatalf("restored content differs for %s", name)
		}
	}
	var before, after unix.Stat_t
	ok(t, unix.Stat(src+"/data", &before))
	ok(t, unix.Stat(dest+"/data", &after))
	t.Logf("allocated bytes: %d -> %d", before.Blocks*512, after.Blocks*512)
	if before.Blocks*512 < size/2 && after.Blocks*512 >= size/2 {
		t.Fatal("restoring mixed 32 KiB buffers filled sparse holes")
	}
}

func TestSparseWritePropagatesErrorBeforeHole(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "closed")
	ok(t, err)
	ok(t, f.Close())
	data := make([]byte, 8192)
	data[0] = 1
	bad(t, writeFile(f, bytes.NewReader(data), int64(len(data))))
}
