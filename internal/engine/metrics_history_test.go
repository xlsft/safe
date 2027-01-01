package engine

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func checkSuccessGauges(t *testing.T, a *App, s repo.Snapshot) {
	t.Helper()
	body := metricsText(a)
	for key, value := range map[string]int64{
		"success_timestamp_seconds": s.Completed.Unix(),
		"logical_bytes":             s.LogicalSize(),
		"uploaded_bytes":            s.Uploaded,
		"reused_bytes":              s.Reused,
	} {
		line := fmt.Sprintf("safe_backup_last_%s{source=%q} %g\n", key, "web", float64(value))
		if !strings.Contains(body, line) {
			t.Errorf("missing %q in metrics:\n%s", line, body)
		}
	}
}

func TestMetricsRestoreLatestSuccess(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	_, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/extra", []byte("new"), 0600))
	latest, err := f.Run(ctx, "web")
	must(t, err)
	a, err := Open(ctx, f.Config(), Options{})
	must(t, err)
	defer a.Close()
	a.refresh(ctx, a.Config())
	checkSuccessGauges(t, a, latest)
}

func TestMetricsFollowApproval(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("a"), 0600))
	must(t, os.WriteFile(f.dir+"/tree/extra", []byte("bc"), 0600))
	first, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.Remove(f.dir+"/tree/extra"))
	for _, approve := range []bool{false, true} {
		held, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		checkSuccessGauges(t, f.App, first)
		must(t, f.Review(ctx, "web", held.ID, approve))
		if !approve {
			checkSuccessGauges(t, f.App, first)
		}
	}
	rows, err := f.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(rows) != 2 || rows[0].LogicalSize() != 1 {
		t.Fatal(rows)
	}
	checkSuccessGauges(t, f.App, rows[0])
}
