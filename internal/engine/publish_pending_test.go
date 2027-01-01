package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

// Accept the whole request, then let the caller see a cancellation and a
// consistent 404. Only forward the accepted PUT once the test releases it.
func delayPublication(t *testing.T, f *archive, kind string) (context.Context, func()) {
	ctx := t.Context()
	child, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	u, err := url.Parse(os.Getenv("SAFE_TEST_S3"))
	must(t, err)
	proxy := httputil.NewSingleHostReverseProxy(u)
	release := make(chan struct{})
	done := make(chan int, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || !strings.Contains(r.URL.Path, "/"+kind+"/") {
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		req := r.Clone(ctx)
		req.Body = io.NopCloser(bytes.NewReader(raw))
		f.fault.Store(nil)
		cancel()
		<-release
		out := httptest.NewRecorder()
		proxy.ServeHTTP(out, req)
		done <- out.Code
		w.WriteHeader(504)
	})
	f.fault.Store(&h)
	return child, func() {
		close(release)
		if child.Err() == nil {
			t.Fatal("final PUT was not sent")
		}
		if code := <-done; code != 200 {
			t.Errorf("late PUT: %d", code)
		}
	}
}

func restartPublication(t *testing.T, f *archive) {
	c := f.Config()
	must(t, f.Close())
	a, err := Open(t.Context(), c, f.opts)
	must(t, err)
	f.App = a
}

func TestCommitPendingAfterCancel(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, f.Verify(ctx, "archive", true))
	var events []string
	f.opts.OnEvent = func(e event.Event) { events = append(events, e.Kind) }
	child, release := delayPublication(t, f, "commits")
	s, err := f.RunOccurrence(child, "web", repo.Nonce())
	if !errors.Is(err, ErrUnconfirmed) || errors.Is(err, repo.ErrMissing) {
		t.Error(err)
	}
	restartPublication(t, f)
	_, err = f.ResolveOccurrence(ctx, "web", s.Run)
	if !errors.Is(err, ErrUnconfirmed) || len(events) != 0 {
		t.Error(err, events)
	}
	if _, err = f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true); !errors.Is(err, ErrUnconfirmed) {
		t.Error("prune while pending", err)
	}
	release()
	after, err := f.ResolveOccurrence(ctx, "web", s.Run)
	must(t, err)
	if after.ID != s.ID || strings.Join(events, ",") != "completed" {
		t.Error(after, events)
	}
	must(t, f.Verify(ctx, "archive", true))
}

func TestCommitApprovalOutrunsReject(t *testing.T) {
	for _, approve := range []bool{true, false} {
		f := newArchive(t)
		ctx := t.Context()
		must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
		s, e := f.Run(ctx, "web")
		if !errors.Is(e, ErrHeld) {
			t.Fatal(e)
		}
		kind := "rejected"
		if approve {
			kind = "commits"
		}
		child, release := delayPublication(t, f, kind)
		if err := f.Review(child, "web", s.ID, approve); !errors.Is(err, ErrUnconfirmed) {
			t.Error(err)
		}
		restartPublication(t, f)
		if err := f.Review(ctx, "web", s.ID, !approve); !errors.Is(err, ErrUnconfirmed) {
			t.Error("opposite decision while pending", err)
		}
		release()
		must(t, f.Verify(ctx, "archive", true))
		got, err := f.Probe(ctx, "web", s.Run)
		if got.ID != s.ID || approve && err != nil || !approve && !errors.Is(err, repo.ErrRejected) {
			t.Fatal(got, err)
		}
	}
}

func dropPublication(f *archive, kind string) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/"+kind+"/") {
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	f.fault.Store(&h)
}

func TestCommitResumeMissingReceipt(t *testing.T) {
	for _, kind := range []string{"commits", "holds"} {
		t.Run(kind, func(t *testing.T) {
			f := newArchive(t)
			ctx := t.Context()
			if kind == "holds" {
				must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
			}
			dropPublication(f, kind)
			s, err := f.RunOccurrence(ctx, "web", repo.Nonce())
			if !errors.Is(err, ErrUnconfirmed) {
				t.Fatal(err)
			}
			restartPublication(t, f)
			f.deny("PUT", "/"+kind+"/")
			if _, err = f.RunOccurrence(ctx, "web", s.Run); !errors.Is(err, ErrUnconfirmed) {
				t.Fatal(err)
			}
			f.fault.Store(nil)
			must(t, os.WriteFile(f.dir+"/tree/item", []byte("changed"), 0600))
			if _, err = f.Probe(ctx, "web", s.Run); !errors.Is(err, ErrUnconfirmed) {
				t.Fatal(err)
			}
			got, err := f.RunOccurrence(ctx, "web", s.Run)
			if got != s || kind == "holds" && !errors.Is(err, ErrHeld) || kind == "commits" && err != nil {
				t.Fatal(got, err)
			}
			must(t, f.Verify(ctx, "archive", true))
		})
	}
}

func TestCommitResumeDecision(t *testing.T) {
	for _, approve := range []bool{true, false} {
		f := newArchive(t)
		ctx := t.Context()
		must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
		s, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		kind := "rejected"
		if approve {
			kind = "commits"
		}
		dropPublication(f, kind)
		if err = f.Review(ctx, "web", s.ID, approve); !errors.Is(err, ErrUnconfirmed) {
			t.Fatal(err)
		}
		restartPublication(t, f)
		f.deny("PUT", "/"+kind+"/")
		if err = f.Review(ctx, "web", s.ID, approve); !errors.Is(err, ErrUnconfirmed) {
			t.Fatal(err)
		}
		f.fault.Store(nil)
		if _, err = f.Run(ctx, "web"); !errors.Is(err, ErrUnconfirmed) {
			t.Fatal(err)
		}
		must(t, f.Review(ctx, "web", s.ID, approve))
		got, err := f.Probe(ctx, "web", s.Run)
		if got.ID != s.ID || approve && err != nil || !approve && !errors.Is(err, repo.ErrRejected) {
			t.Fatal(got, err)
		}
		must(t, f.Verify(ctx, "archive", true))
	}
}

func TestCommitKnownRefusal(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	f.deny("PUT", "/commits/")
	s, err := f.Run(ctx, "web")
	if err == nil || errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	f.fault.Store(nil)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("changed"), 0600))
	got, err := f.RunOccurrence(ctx, "web", s.Run)
	must(t, err)
	if got.ID == s.ID || got.Bytes != 7 {
		t.Fatal(got)
	}
}

func TestCommitJournalFailure(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	blank := c.Clone()
	blank.Runtime.State = t.TempDir()
	if err = checkPublications(blank, r); !os.IsNotExist(err) {
		t.Error(err)
	}
	previous, err := f.Run(ctx, "web")
	must(t, err)
	path := publicationPath(c, r, "web")
	must(t, os.Mkdir(path, 0700))
	_, err = f.Run(ctx, "web")
	reject(t, err)
	must(t, os.Remove(path))
	must(t, os.WriteFile(path, []byte("bad"), 0600))
	_, err = f.Run(ctx, "web")
	if !errors.Is(err, repo.ErrCorrupt) {
		t.Fatal(err)
	}
	must(t, os.Chmod(path, 0644))
	reject(t, f.Review(ctx, "web", previous.ID, false))
	must(t, os.Remove(path))
	dropPublication(f, "commits")
	s, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatal(err)
	}
	f.fault.Store(nil)
	if _, err = pendingPublication(ctx, c, r, "web", nil, nil); !errors.Is(err, ErrUnconfirmed) {
		t.Fatal("changed baseline", err)
	}
	got, err := f.RunOccurrence(ctx, "web", s.Run)
	must(t, err)
	if got != s {
		t.Fatal(got)
	}
}
