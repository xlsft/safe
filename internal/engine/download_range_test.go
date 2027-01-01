package engine

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestShortRangeUnrelatedPage(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	w := r.Begin(ctx, "web", "server", "root", repo.Nonce())
	must(t, w.Add(repo.Entry{Path: []byte("item"), Kind: "file", Size: 3}, strings.NewReader("abc")))
	// Force the next entry onto a separate manifest page.
	must(t, w.Add(repo.Entry{
		Path: []byte("other"), Kind: "file",
		Metadata: map[string]string{"large": strings.Repeat("a", 512<<10)},
	}, nil))
	s, err := w.Finish()
	must(t, err)
	s, err = r.Commit(ctx, s, "")
	must(t, err)
	x, err := f.Export(ctx, "web@"+s.ID, "/item")
	must(t, err)
	defer x.Close()

	var unrelated atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if r.Method == "GET" && strings.Contains(key, "/manifests/") &&
			!strings.HasSuffix(key, "/"+s.ID) && !strings.HasSuffix(key, "/"+s.First) {
			unrelated.Add(1)
			http.Error(w, "unavailable page", http.StatusNotFound)
		}
	})
	f.fault.Store(&h)
	for _, tc := range []struct {
		start int64
		want  string
	}{{0, "i"}, {512, "abc"}, {514, "c\x00"}, {1023, "\x00"}} {
		var buf bytes.Buffer
		must(t, x.WriteRange(ctx, &buf, tc.start, int64(len(tc.want))))
		if buf.String() != tc.want || unrelated.Load() != 0 {
			t.Fatalf("range at %d: got %q, unrelated GETs %d", tc.start, buf.String(), unrelated.Load())
		}
	}
	// Preparation must still validate the entire manifest.
	if other, err := f.Export(ctx, "web@"+s.ID, "/item"); err == nil {
		other.Close()
		t.Fatal("preparation skipped an unreadable page")
	}
	if unrelated.Load() == 0 {
		t.Fatal("test did not reach a second page")
	}
	f.deny("GET", "/manifests/")
	reject(t, x.WriteRange(ctx, io.Discard, 0, 1))
}
