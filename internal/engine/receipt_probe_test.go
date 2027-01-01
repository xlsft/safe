package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestResolvePinsLostAcknowledgement(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	_, err = f.Run(ctx, "web")
	must(t, err)
	snap := loseReceiptReply(t, f, repo.Nonce())
	got, err := f.ResolveOccurrence(ctx, "web", snap.Run)
	must(t, err)
	if got.ID != snap.ID {
		t.Fatal(got)
	}
	removeReceipt(t, r, got, "commits")
	if err = f.Verify(ctx, "archive", true); !errors.Is(err, repo.ErrCorrupt) {
		t.Error("full verification succeeded after loss of confirmed commit")
	}
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new data"), 0600))
	next, err := f.RunOccurrence(ctx, "web", snap.Run)
	if !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("same run %v, old size %d, new size %d, ID changed %v", snap.Run == next.Run, snap.Bytes, next.Bytes, snap.ID != next.ID)
	}
}

func loseReceiptReply(t *testing.T, f *archive, id string) repo.Snapshot {
	ctx := t.Context()
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	u, err := url.Parse(os.Getenv("SAFE_TEST_S3"))
	must(t, err)
	proxy := httputil.NewSingleHostReverseProxy(u)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/commits/") {
			return
		}
		if r.Method == "GET" && child.Err() != nil {
			w.WriteHeader(403)
		}
		if r.Method != "PUT" {
			return
		}
		out := httptest.NewRecorder()
		proxy.ServeHTTP(out, r)
		if out.Code != 200 {
			t.Error(out.Code)
		}
		cancel()
		w.WriteHeader(504)
	})
	f.fault.Store(&h)
	snap, err := f.RunOccurrence(child, "web", id)
	f.fault.Store(nil)
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	return snap
}

func TestProbeRequiresDurableHistory(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	snap := loseReceiptReply(t, f, repo.Nonce())
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("prefix"), "/commits/") {
			w.WriteHeader(200)
			_, _ = w.Write([]byte("<ListBucketResult><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>"))
		}
	})
	f.fault.Store(&h)
	if _, err := f.ResolveOccurrence(ctx, "web", snap.Run); !errors.Is(err, ErrUnconfirmed) {
		t.Error("confirmed despite stale list", err)
	}
	if _, err := f.RunOccurrence(ctx, "web", snap.Run); !errors.Is(err, ErrUnconfirmed) && !errors.Is(err, repo.ErrCorrupt) {
		t.Error("replayed despite stale list", err)
	}
	f.fault.Store(nil)
	got, err := f.Probe(ctx, "web", snap.Run)
	must(t, err)
	if got.ID != snap.ID {
		t.Error("lost run")
	}
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	removeReceipt(t, r, snap, "commits")
	if _, err := f.Probe(ctx, "web", snap.Run); !errors.Is(err, ErrUnconfirmed) {
		t.Error("missing pinned receipt appears final", err)
	}
}
