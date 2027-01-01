package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/secret"
)

// Trigger cancellation between the two create-only writes without racing a timer.
type cancelOnRecoveryKey struct {
	context.Context
	cancel context.CancelFunc
	path   string
}

func (c cancelOnRecoveryKey) Err() error {
	if _, err := os.Stat(c.path); err == nil {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRecoverKeychainBatch(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	original := secret.From(f.Config())
	for i := range 32 {
		value := bytes.Repeat([]byte{0, byte(i), 255}, 128)
		must(t, original.Put(fmt.Sprintf("worker_%d", i), value))
	}
	want, err := original.Entries()
	must(t, err)
	key, err := f.ExportRecovery(ctx)
	must(t, err)
	digest := strings.TrimSuffix(filepath.Base(key), ".age")
	must(t, os.Remove(original.File))
	must(t, os.Remove(original.Key))
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))

	t.Run("cancel before publication", func(t *testing.T) {
		dest := t.TempDir() + "/restored"
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := cancelOnRecoveryKey{child, cancel, dest + "/private/safe.agekey"}
		if err := f.RecoverBundle(stop, "archive", digest, dest); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected canceled recovery, got %v", err)
		}
		if _, err := os.Lstat(dest + "/keychain.age"); !os.IsNotExist(err) {
			t.Fatalf("canceled recovery published a keychain: %v", err)
		}
	})

	t.Run("fresh destination", func(t *testing.T) {
		dest := t.TempDir() + "/restored"
		must(t, f.RecoverBundle(ctx, "archive", digest, dest))
		chain := secret.Chain{File: dest + "/keychain.age", Key: dest + "/private/safe.agekey"}
		got, err := chain.Entries()
		must(t, err)
		if !maps.EqualFunc(got, want, bytes.Equal) {
			t.Fatal("recovered keychain differs from the export")
		}
	})
}
