package engine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/schedule"
)

func TestMetricsRefreshAfterManualRecovery(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	store := c.Stores["archive"]
	store.Verify = nil
	c.Stores["archive"] = store
	src := c.Sources["web"]
	src.Limits.Timeout = "1m"
	c.Sources["web"] = src
	_, err := schedule.Load(c, "run-web", src.Schedule, time.Now().Add(-2*time.Minute))
	must(t, err)
	events := make(chan string, 8)
	f.opts.OnEvent = func(ev event.Event) { events <- ev.Kind }
	must(t, os.Rename(f.dir+"/tree", f.dir+"/offline"))
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	defer func() { stop(); must(t, <-done) }()
	wait := func(kind string) {
		t.Helper()
		for {
			select {
			case got := <-events:
				if got == kind {
					return
				}
			case <-ctx.Done():
				t.Fatal("missing", kind)
			}
		}
	}
	wait("failed")
	must(t, os.Rename(f.dir+"/offline", f.dir+"/tree"))
	external, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer external.Close()
	snap, err := external.Run(t.Context(), "web")
	must(t, err)
	wait("recovered")
	for !strings.Contains(metricsText(f.App), `safe_snapshots{source="web"} 1`) {
		select {
		case <-ctx.Done():
			t.Fatal(metricsText(f.App))
		case <-time.After(10 * time.Millisecond):
		}
	}
	checkSuccessGauges(t, f.App, snap)
	if text := metricsText(f.App); strings.Contains(text, `result="completed"`) {
		t.Fatal("external run counted twice", text)
	}
}

func TestMetricsManualParentTimestamp(t *testing.T) {
	c := senderSchedule(t, "1h")
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	now := time.Now()
	tick := &schedule.Tick{Key: "run-system", Alert: true, Next: now.Add(-2 * time.Minute)}
	a.metrics.run("system", repo.Snapshot{Completed: now.Add(-time.Minute), LogicalBytes: 3}, nil, now, true)
	recordManual(c, "system", now)
	if !a.recoverManual(c, tick) {
		t.Fatal(tick)
	}
	want := fmt.Sprintf("safe_backup_last_success_timestamp_seconds{source=\"system\"} %g\n", float64(now.Unix()))
	if text := metricsText(a); !strings.Contains(text, want) || strings.Contains(text, "_bytes") {
		t.Fatal(text)
	}

	a.metrics.run("system", repo.Snapshot{Completed: now, LogicalBytes: 8}, nil, now, true)
	a.manualParentMetric("system", c.Sources["system"], now)
	if text := metricsText(a); !strings.Contains(text, `safe_backup_last_logical_bytes{source="system"} 8`) {
		t.Fatal(text)
	}
}
