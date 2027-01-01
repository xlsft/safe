package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestMetricsIgnoreMovedRunAndProbe(t *testing.T) {
	f := newArchive(t)
	ctx, old := t.Context(), f.Config()
	old.Recovery = nil
	old.Stores["extra"] = f.extraStore(t, "backup/").Stores["extra"]
	must(t, f.Init(ctx, "extra"))
	_, err := f.Run(ctx, "web")
	must(t, err)
	next := old.Clone()
	src := next.Sources["web"]
	src.To = "extra"
	next.Sources["web"] = src
	must(t, f.Reload(ctx, next))
	if text := metricsText(f.App); strings.Contains(text, `safe_backup_last_logical_bytes{source="web"}`) {
		t.Error("retained previous store gauges", text)
	}
	f.refresh(ctx, next)
	check := func() {
		t.Helper()
		text := metricsText(f.App)
		if !strings.Contains(text, "safe_snapshots{source=\"web\"} 0\n") || !strings.Contains(text, "safe_backup_last_success_timestamp_seconds{source=\"web\"} 0\n") || strings.Contains(text, `safe_backup_last_logical_bytes{source="web"}`) {
			t.Error(text)
		}
	}
	// A worker already admitted with the previous plan may finish after reload.
	run := repo.Nonce()
	_, err = f.executePlan(ctx, old, "web", run, nil)
	must(t, err)
	check()
	_, err = f.resolveOccurrence(ctx, next, "web", run, old.Sources["web"])
	must(t, err)
	check()
}

func TestMetricsIgnoreMovedParent(t *testing.T) {
	ctx, c := t.Context(), senderSchedule(t, "1h")
	a, err := Open(ctx, c, Options{Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
		return repo.Snapshot{Root: repo.Root{Run: q.Run, Bytes: 8}, Completed: time.Now()}, nil
	}})
	must(t, err)
	defer a.Close()
	_, err = a.Run(ctx, "system")
	must(t, err)
	q := offer("system", repo.Nonce(), c.Sources["system"])
	deferred, publish := DeferCommandResult(ctx)
	must(t, ResolveCommand(deferred, a, q))
	source := c.Sources["system"]
	source.Parent = "other"
	c.Sources["system"] = source
	must(t, a.Reload(ctx, c))
	publish()
	text := metricsText(a)
	if strings.Contains(text, "safe_backup_last_") || !strings.Contains(text, `safe_backup_runs_total{source="system",result="completed"} 2`) {
		t.Fatal(text)
	}
}
