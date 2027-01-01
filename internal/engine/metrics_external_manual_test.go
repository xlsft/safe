package engine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestObserveExternalManual(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx) }()
	defer func() { stop(); must(t, <-done) }()
	wait := func(want string) {
		t.Helper()
		for !strings.Contains(metricsText(a), want+"\n") {
			select {
			case <-ctx.Done():
				t.Fatal(want, metricsText(a))
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	const first = `safe_backup_runs_total{source="web",result="completed"} 1`
	wait(first)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("abcdefghi"), 0600))
	snap, err := f.Run(ctx, "web")
	must(t, err)
	wait(`safe_snapshots{source="web"} 2`)
	checkSuccessGauges(t, a, snap)
	if text := metricsText(a); !strings.Contains(text, first+"\n") {
		t.Fatal("counted external run", text)
	}
}

func TestObserveExternalParentManual(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				return repo.Snapshot{Root: repo.Root{Run: q.Run}, LogicalBytes: 3, Completed: time.Now()}, nil
			},
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 2*time.Second)
		recordManual(c, "system", time.Now().Add(-time.Hour))
		serveFor(t, a, 2*time.Second)
		must(t, os.WriteFile(manualPath(c, "system"), []byte("bad"), 0600))
		serveFor(t, a, 2*time.Second)
		if text := metricsText(a); !strings.Contains(text, `safe_backup_last_logical_bytes{source="system"} 3`) {
			t.Fatal("stale or malformed checkpoint replaced current gauges", text)
		}
		completed := time.Now()
		recordManual(c, "system", completed)
		serveFor(t, a, 2*time.Second)
		want := fmt.Sprintf("safe_backup_last_success_timestamp_seconds{source=%q} %g\n", "system", float64(completed.Unix()))
		if text := metricsText(a); !strings.Contains(text, want) || strings.Contains(text, "_bytes") {
			t.Fatal(text)
		}
	})
}
