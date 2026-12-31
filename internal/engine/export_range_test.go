package engine

import (
	"bytes"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExportRangeFetchesOnlyOverlappingBlocks(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	const block = 1 << 20
	data := make([]byte, 7*block+31)
	for i := range data {
		data[i] = byte(i/block + i%251)
	}
	must(t, os.WriteFile(f.dir+"/tree/item", data, 0600))
	_, err := f.Run(ctx, "web")
	must(t, err)
	var gets atomic.Int32
	count := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/blocks/") {
			gets.Add(1)
		}
	})
	f.fault.Store(&count)
	x, err := f.Export(ctx, "web@latest", "/item")
	must(t, err)
	defer x.Close()
	if n := gets.Swap(0); n != 8 {
		t.Fatalf("export preparation fetched %d blocks, want 8", n)
	}
	for _, tc := range []struct {
		offset, length int
		blocks         int32
	}{
		{len(data) - 1, 1, 1},
		{7 * block, 31, 1},
		{7*block - 1, 2, 2},
		{2*block + 13, block - 13, 1},
	} {
		var out bytes.Buffer
		must(t, x.WriteRange(ctx, &out, 512+int64(tc.offset), int64(tc.length)))
		if !bytes.Equal(out.Bytes(), data[tc.offset:tc.offset+tc.length]) {
			t.Fatalf("incorrect range at %d", tc.offset)
		}
		if n := gets.Swap(0); n != tc.blocks {
			t.Errorf("read %d bytes at %d: fetched %d blocks, want %d", tc.length, tc.offset, n, tc.blocks)
		}
	}
	var header bytes.Buffer
	must(t, x.WriteRange(ctx, &header, 1, 3))
	if header.String() != "tem" || gets.Load() != 0 {
		t.Fatalf("header %q, fetched %d blocks", header.Bytes(), gets.Load())
	}
}
