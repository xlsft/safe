package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestReloadPreservesPendingCleanup(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	c := f.Config()
	c.Recovery = nil
	web := c.Sources["web"].Server
	web.Hooks.Before = []string{"/usr/bin/touch", f.dir + "/down"}
	web.Hooks.After = []string{"/bin/sh", "-c", `test -f "$1/ready" && rm "$1/down"`, "_", f.dir}
	if _, err := f.Run(ctx, "web"); !errors.Is(err, errCleanup) {
		t.Fatal("expected failed after", err)
	}
	next := c.Clone()
	next.Sources["web"] = next.Sources["files"]
	delete(next.Sources, "files")
	changed := c.Clone()
	changed.Sources["web"].Server.Hooks.After = []string{"/usr/bin/true"}
	removed := c.Clone()
	delete(removed.Sources, "web")
	for name, plan := range map[string]*config.Config{"switch": next, "change": changed, "remove": removed} {
		t.Run(name, func(t *testing.T) {
			if err := f.Reload(ctx, plan); err == nil || !strings.Contains(err.Error(), "cleanup") {
				t.Errorf("reload should preserve outstanding cleanup, got %v", err)
			}
			if f.Config() != c {
				t.Error("failed reload replaced the active plan")
			}
		})
	}
	_, err := os.Stat(f.dir + "/down")
	must(t, err)
	// An unrelated change still permits recovery with the recorded command.
	compatible := c.Clone()
	delete(compatible.Sources, "files")
	must(t, f.Reload(ctx, compatible))
	must(t, os.WriteFile(f.dir+"/ready", nil, 0600))
	must(t, f.Cleanup(ctx, "web"))
	if _, err := os.Stat(f.dir + "/down"); !os.IsNotExist(err) {
		t.Fatal("service was not resumed", err)
	}
	must(t, f.Reload(ctx, next))
	snap, err := f.Run(ctx, "web")
	must(t, err)
	if snap.Kind != "s3" {
		t.Fatal("expected bucket capture after cleanup", snap)
	}
}

func TestPendingCleanupBlocksBucketAfterRestart(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	c := f.Config()
	c.Sources["web"].Server.Hooks.After = []string{"/usr/bin/false"}
	if _, err := f.Run(ctx, "web"); !errors.Is(err, errCleanup) {
		t.Fatal("expected failed after", err)
	}
	must(t, f.Close())
	for _, route := range []string{"local", "parent"} {
		t.Run(route, func(t *testing.T) {
			next := c.Clone()
			source := next.Sources["files"]
			if route == "parent" {
				next.Node = &config.Node{Name: "gitlab", Network: "demo", Parent: "vault"}
				source.To, source.Parent = "", "backup"
			}
			next.Sources["web"] = source
			delete(next.Sources, "files")
			a, err := Open(ctx, next, Options{Forward: func(_ context.Context, _ Offer, send Capture) (repo.Snapshot, error) {
				return repo.Snapshot{}, send(func(repo.Entry, io.Reader) error {
					t.Error("forwarded data while cleanup pending")
					return nil
				})
			}})
			must(t, err)
			defer a.Close()
			snap, err := a.Run(ctx, "web")
			if err == nil || !strings.Contains(err.Error(), "outstanding cleanup") || snap.ID != "" {
				t.Errorf("expected pending cleanup to block capture, got %v, %v", snap.ID, err)
			}
			_, err = os.Stat(c.Runtime.State + "/cleanup-web.json")
			must(t, err)
			rows, err := a.Snapshots(ctx, "archive", false)
			must(t, err)
			if len(rows) != 0 {
				t.Error("snapshot published before cleanup")
			}
		})
	}
}

func TestReloadDetectsCleanupDuringStoreCheck(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	c.Sources["web"].Server.Hooks.After = []string{"/usr/bin/false"}
	next := c.Clone()
	next.Sources["web"] = next.Sources["files"]
	store := next.Stores["archive"]
	store.Repository.Identity = config.Secret{File: f.dir + "/alternate"}
	next.Stores["archive"] = store

	// Simulate a run leaving a pending journal during store validation.
	resolve := f.resolver(c)
	f.opts.Resolve = func(ref config.Secret) ([]byte, error) {
		if ref == store.Repository.Identity {
			data, err := json.Marshal(c.Sources["web"].Server)
			must(t, err)
			must(t, os.WriteFile(c.Runtime.State+"/cleanup-web.json", data, 0600))
			return []byte(f.online.String()), nil
		}
		return resolve(ref)
	}
	if err := f.Reload(t.Context(), next); err == nil || !strings.Contains(err.Error(), "cleanup") {
		t.Fatalf("reload missed cleanup created during store check: %v", err)
	}
	if f.Config() != c {
		t.Fatal("active plan replaced despite pending cleanup")
	}
}

func TestReloadPreservesRunningHookPlan(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	c := f.Config()
	c.Recovery = nil
	c.Sources["web"].Server.Hooks.After = []string{"/usr/bin/touch", f.dir + "/old"}
	next := c.Clone()
	next.Sources["web"].Server.Hooks.After = []string{"/usr/bin/touch", f.dir + "/new"}
	changed := false
	err := f.capture(ctx, c, "web", c.Sources["web"], func(_ repo.Entry, r io.Reader) error {
		if !changed {
			if err := f.Reload(ctx, next); err != nil {
				return err
			}
			changed = true
		}
		if r != nil {
			_, err := io.Copy(io.Discard, r)
			return err
		}
		return nil
	})
	must(t, err)
	if !changed {
		t.Fatal("no reload during capture")
	}
	_, err = os.Stat(f.dir + "/old")
	must(t, err)
	if _, err = os.Stat(f.dir + "/new"); !os.IsNotExist(err) {
		t.Fatal("used new cleanup for existing capture")
	}
	_, err = f.Run(ctx, "web")
	must(t, err)
	_, err = os.Stat(f.dir + "/new")
	must(t, err)
}
