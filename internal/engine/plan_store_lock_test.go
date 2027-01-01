package engine

import (
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/state"
)

func TestReloadPreservesPruneLockAcrossStoreRename(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	original := f.App.Config()
	original.Recovery = nil
	a, err := Open(ctx, original, Options{})
	must(t, err)
	defer a.Close()
	must(t, a.Verify(ctx, "archive", true))

	next := f.extraStore(t, "backup/")
	next.Recovery = nil
	next.Stores["renamed"] = next.Stores["archive"]
	delete(next.Stores, "archive")
	for name, s := range next.Sources {
		s.To = "renamed"
		next.Sources[name] = s
	}
	setup, err := Open(ctx, next, Options{})
	must(t, err)
	defer setup.Close()
	must(t, setup.Init(ctx, "extra"))

	started, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/store.json") && paused.CompareAndSwap(false, true) {
			close(started)
			<-release
		}
	})
	f.fault.Store(&h)
	done := make(chan error, 1)
	go func() {
		_, err := a.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
		done <- err
	}()
	func() {
		defer close(release)
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("prune did not start")
		}
		busy := func(name string) {
			if err := a.Verify(ctx, name, true); !errors.Is(err, state.ErrBusy) {
				t.Errorf("verification of %q during prune returned %v", name, err)
			}
		}
		busy("archive")
		must(t, a.Reload(ctx, next))
		busy("renamed")
		must(t, a.Verify(ctx, "extra", true))
	}()
	must(t, <-done)
	must(t, a.Verify(ctx, "renamed", true))
}

func TestStoreLockFollowsRepositoryAcrossProfiles(t *testing.T) {
	c := &config.Config{Runtime: config.Runtime{State: t.TempDir()}}
	lock := func(name, profile, bucket string, exclusive bool) (func(), error) {
		c.Stores = map[string]config.Store{name: {S3: config.S3{Bucket: bucket, Prefix: "backup/", Profile: profile}}}
		return lockStore(c, name, exclusive)
	}
	read, err := lock("archive", "default", "one", false)
	must(t, err)
	defer read()
	second, err := lock("renamed", "alternate", "one", false)
	must(t, err)
	second()
	if _, err := lock("renamed", "alternate", "one", true); !errors.Is(err, state.ErrBusy) {
		t.Fatalf("exclusive lock bypassed reader: %v", err)
	}
	// Failed acquisition must release the name lock.
	other, err := lock("renamed", "alternate", "two", true)
	must(t, err)
	defer other()
	if _, err := state.Lock(c.Runtime.State, "store-renamed", false); !errors.Is(err, state.ErrBusy) {
		t.Fatalf("legacy lock bypassed writer: %v", err)
	}
}
