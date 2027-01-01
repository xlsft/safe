package engine

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestSelectorsRejectIncompleteHistory(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	first, err := f.Run(ctx, "web")
	must(t, err)
	r, err := f.repository(ctx, f.Config(), "archive", nil)
	must(t, err)

	// Preserve the first listing. GET and HEAD will still see both receipts.
	const commits = "v1/shared/commits/"
	var item string
	must(t, r.Storage.Walk(ctx, commits, func(key string, ts time.Time) error {
		item = fmt.Sprintf("<Contents><Key>backup/%s</Key><LastModified>%s</LastModified></Contents>",
			key, ts.UTC().Format(time.RFC3339))
		return nil
	}))
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new"), 0600))
	last, err := f.Run(ctx, "web")
	must(t, err)
	stale := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Query().Get("prefix"), "backup/"+commits) {
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "<ListBucketResult><KeyCount>1</KeyCount>"+
				"<IsTruncated>false</IsTruncated>%s</ListBucketResult>", item)
		}
	})
	f.fault.Store(&stale)
	dest := f.dir + "/latest"
	if err := f.Restore(ctx, "archive", "web@latest", dest); !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("restored from an incomplete listing: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("created the restore destination")
	}
	x, err := f.Export(ctx, "web@latest", "")
	if x != nil {
		x.Close()
	}
	if x != nil || !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("prepared a stale export: %v", err)
	}
	if _, _, err := f.Lookup(ctx, "", "web@"+first.Tag); !errors.Is(err, repo.ErrCorrupt) {
		t.Errorf("revived an expired tag: %v", err)
	}
	for _, holds := range []bool{false, true} {
		rows, err := f.Snapshots(ctx, "archive", holds)
		if len(rows) != 0 || !errors.Is(err, repo.ErrCorrupt) {
			t.Errorf("listed unchecked history (holds=%v): %v", holds, err)
		}
	}

	must(t, f.Restore(ctx, "archive", "web@"+last.ID, f.dir+"/pinned"))
	data, err := os.ReadFile(f.dir + "/pinned/item")
	must(t, err)
	if string(data) != "new" {
		t.Fatalf("restored %q by full ID", data)
	}
	x, err = f.Export(ctx, "web@"+last.ID, "")
	must(t, err)
	x.Close()
	if x.Snapshot.ID != last.ID {
		t.Fatal("wrong pinned export")
	}

	// Do not issue a second, unchecked LIST after validating the first.
	var lists atomic.Int32
	flaky := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Query().Get("prefix"), "backup/"+commits) && lists.Add(1) > 1 {
			stale(w, req)
		}
	})
	f.fault.Store(&flaky)
	_, got, err := f.Lookup(ctx, "", "web@latest")
	must(t, err)
	if got.ID != last.ID || lists.Load() != 1 {
		t.Fatal("selector did not use the verified listing")
	}
	f.fault.Store(nil)
	_, _, err = f.Lookup(ctx, "", "web@"+first.Tag)
	if !errors.Is(err, repo.ErrMissing) {
		t.Fatalf("expired tag remained visible: %v", err)
	}
}

func TestSelectorsLeaveFreshStateUnpinned(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	s, err := f.Run(ctx, "web")
	must(t, err)
	c := f.App.Config()
	c.Runtime.State = f.dir + "/fresh"
	fresh, err := Open(ctx, c, Options{})
	must(t, err)
	defer fresh.Close()
	rows, err := fresh.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(rows) != 1 || rows[0].Tag != s.Tag {
		t.Fatal("missing tag on fresh machine")
	}
	must(t, fresh.Restore(ctx, "archive", "web@"+s.Tag, f.dir+"/fresh-restore"))
	if _, err := os.Lstat(c.Runtime.State + "/.safe-verify"); !os.IsNotExist(err) {
		t.Errorf("read-only selection initialized verification state: %v", err)
	}
}
