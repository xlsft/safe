package engine

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
)

func TestGCRetirementCorruption(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	key := config.Secret{File: f.dir + "/maintenance"}
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)
	capture := func(data string) {
		t.Helper()
		must(t, os.WriteFile(f.dir+"/tree/item", []byte(data), 0600))
		_, err := f.Run(ctx, "web")
		must(t, err)
	}
	capture("first")
	capture("second")
	must(t, f.Verify(ctx, "archive", true))
	_, err = f.Prune(ctx, "archive", key, true)
	must(t, err)
	capture("third")
	// Keep a valid approval so prune must independently check the marker.
	must(t, f.Verify(ctx, "archive", true))
	onlyMarker := func() string {
		t.Helper()
		var keys []string
		must(t, r.Storage.Walk(ctx, "v1/shared/retired/", func(k string, _ time.Time) error {
			keys = append(keys, k)
			return nil
		}))
		if len(keys) != 1 {
			t.Fatalf("got %d retirement markers, want one", len(keys))
		}
		return keys[0]
	}
	marker := onlyMarker()
	data, err := r.Storage.Get(ctx, marker, 256)
	must(t, err)
	flip := func() {
		t.Helper()
		data[0] ^= 1
		must(t, r.Storage.Delete(ctx, marker))
		must(t, r.Storage.Create(ctx, marker, data))
	}
	flip()
	if _, err = f.Prune(ctx, "archive", key, true); !errors.Is(err, repository.ErrCorrupt) {
		t.Errorf("prune with damaged retirement: %v", err)
	}
	if err = f.Verify(ctx, "archive", true); !errors.Is(err, repository.ErrCorrupt) {
		t.Errorf("verify with damaged retirement: %v", err)
	}
	if onlyMarker() != marker {
		t.Fatal("retired a different snapshot")
	}
	flip()
	must(t, f.Verify(ctx, "archive", true))
	expired, err := f.Prune(ctx, "archive", key, true)
	must(t, err)
	if len(expired) != 1 {
		t.Fatalf("retired %d snapshots after repair, want one", len(expired))
	}
}
