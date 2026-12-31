package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"net/http"
	"strings"
	"sync"
	"time"
)

type counters struct {
	mu     sync.Mutex
	values map[string]float64
}

func (m *counters) record(k string, v float64, delta bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]float64{}
	}
	if delta {
		v += m.values[k]
	}
	m.values[k] = v
}
func (m *counters) add(k, name string, v float64) {
	if name != "" {
		k += fmt.Sprintf("{integration=%q}", name)
	}
	m.record(k, v, true)
}
func (m *counters) run(source string, s repo.Snapshot, err error, begin time.Time) {
	kind := "completed"
	if err != nil {
		kind = "failed"
	}
	if errors.Is(err, ErrHeld) {
		kind = "held"
	}
	m.record(fmt.Sprintf("safe_backup_runs_total{source=%q,result=%q}", source, kind), 1, true)
	label := fmt.Sprintf("{source=%q}", source)
	m.record("safe_backup_last_duration_seconds"+label, time.Since(begin).Seconds(), false)
	if err == nil {
		for k, v := range map[string]int64{"success_timestamp_seconds": s.Completed.Unix(), "logical_bytes": s.LogicalSize(), "uploaded_bytes": s.Uploaded, "reused_bytes": s.Reused} {
			m.record("safe_backup_last_"+k+label, float64(v), false)
		}
	}
}

// RecordClaimLimit counts throttled download claims without exposing grant or client IDs.
func (a *App) RecordClaimLimit() {
	a.metrics.record("safe_share_claim_rate_limited_total", 1, true)
}

func (a *App) Metrics() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		var b strings.Builder
		m := &a.metrics
		m.mu.Lock()
		for k, v := range m.values {
			fmt.Fprintf(&b, "%s %g\n", k, v)
		}
		m.mu.Unlock()
		fmt.Fprintf(&b, "safe_runs_active %d\n", len(a.available))
		_, _ = w.Write([]byte(b.String()))
	})
}

func (m *counters) history(source string, rows []repo.Snapshot, held int) {
	label := fmt.Sprintf("{source=%q}", source)
	m.record("safe_snapshots"+label, float64(len(rows)), false)
	m.record("safe_holds"+label, float64(held), false)
	stamp := 0.0
	if len(rows) > 0 {
		stamp = float64(rows[0].Completed.Unix())
	}
	m.record("safe_backup_last_success_timestamp_seconds"+label, stamp, false)
}
func (a *App) refresh(ctx context.Context, c *config.Config) {
	for name, v := range c.Sources {
		r, e := a.repository(ctx, c, v.To, nil)
		if e != nil {
			continue
		}
		a.refreshSource(ctx, r, name)
	}
}

func (a *App) refreshSource(ctx context.Context, r *repo.Repo, name string) {
	rows, e := r.History(ctx, name, false)
	if e != nil {
		return
	}
	held, e := r.History(ctx, name, true)
	if e == nil {
		a.metrics.history(name, rows, len(held))
	}
}
