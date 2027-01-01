package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type counters struct {
	mu         sync.Mutex
	values     map[string]float64
	generation map[string]uint64
	latest     map[string]time.Time
}

func (m *counters) lock() {
	m.mu.Lock()
	if m.values == nil {
		m.values = map[string]float64{}
		m.generation = map[string]uint64{}
		m.latest = map[string]time.Time{}
	}
}

func (m *counters) record(k string, v float64, delta bool) {
	m.lock()
	defer m.mu.Unlock()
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
func (m *counters) run(source string, s repo.Snapshot, err error, begin time.Time, current bool) {
	kind := "completed"
	if err != nil {
		kind = "failed"
	}
	if errors.Is(err, ErrHeld) {
		kind = "held"
	}
	label := fmt.Sprintf("{source=%q}", source)
	m.lock()
	defer m.mu.Unlock()
	m.values[fmt.Sprintf("safe_backup_runs_total{source=%q,result=%q}", source, kind)]++
	if !current {
		return
	}
	m.values["safe_backup_last_duration_seconds"+label] = time.Since(begin).Seconds()
	// A delayed receipt counts as an attempt, but may predate a newer
	// success even within the same exported Unix second.
	if err == nil && !s.Completed.Before(m.latest[label]) {
		m.generation[source]++
		m.successLocked(label, s)
	}
}

func (m *counters) successLocked(label string, s repo.Snapshot) {
	m.latest[label] = s.Completed
	m.values["safe_backup_last_success_timestamp_seconds"+label] = float64(s.Completed.Unix())
	m.values["safe_backup_last_logical_bytes"+label] = float64(s.LogicalSize())
	m.values["safe_backup_last_uploaded_bytes"+label] = float64(s.Uploaded)
	m.values["safe_backup_last_reused_bytes"+label] = float64(s.Reused)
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

// Receiver routes cannot change on reload. For local sources, compare both
// possible destinations while holding the configuration lock.
func metricRoute(c *config.Config, name string, source config.Source) bool {
	current, ok := c.Sources[name]
	return ok && current.To == source.To && current.Parent == source.Parent || peerName.MatchString(name)
}

// Keep process counters, but invalidate old gauges and any reads in flight.
func (m *counters) forgetRoute(source string) {
	m.lock()
	defer m.mu.Unlock()
	m.generation[source]++
	label := fmt.Sprintf("{source=%q}", source)
	delete(m.latest, label)
	for _, key := range []string{"safe_snapshots", "safe_holds", "safe_backup_last_duration_seconds",
		"safe_backup_last_success_timestamp_seconds"} {
		delete(m.values, key+label)
	}
	m.clearSizesLocked(label)
}

func (a *App) metricHistory(source string, route config.Source, rows []repo.Snapshot, held int) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !metricRoute(a.cfg, source, route) {
		return
	}
	m := &a.metrics
	m.lock()
	defer m.mu.Unlock()
	m.generation[source]++
	m.historyLocked(source, rows, held)
}

func (m *counters) historyLocked(source string, rows []repo.Snapshot, held int) {
	label := fmt.Sprintf("{source=%q}", source)
	m.values["safe_snapshots"+label] = float64(len(rows))
	m.values["safe_holds"+label] = float64(held)
	if len(rows) > 0 {
		m.successLocked(label, rows[0])
		return
	}
	delete(m.latest, label)
	m.values["safe_backup_last_success_timestamp_seconds"+label] = 0
	m.clearSizesLocked(label)
}

// A sender has no local receipts. Its manual checkpoint carries only the
// timestamp. Retain sizes if we already observed the corresponding receipt.
func (a *App) manualParentMetric(name string, source config.Source, completed time.Time) {
	a.parentMetric(name, source, completed, nil)
}

// A successful review probe supplies the receipt without another attempt.
// It can also fill in sizes missing from a checkpoint for the same instant.
func (a *App) parentMetric(name string, source config.Source, completed time.Time, snap *repo.Snapshot) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if source.Parent == "" || !metricRoute(a.cfg, name, source) {
		return
	}
	m := &a.metrics
	m.lock()
	defer m.mu.Unlock()
	label := fmt.Sprintf("{source=%q}", name)
	if snap != nil && !completed.Before(m.latest[label]) {
		m.successLocked(label, *snap)
	} else if completed.After(m.latest[label]) {
		m.latest[label] = completed
		m.values["safe_backup_last_success_timestamp_seconds"+label] = float64(completed.Unix())
		m.clearSizesLocked(label)
	}
}

func (m *counters) clearSizesLocked(label string) {
	delete(m.values, "safe_backup_last_logical_bytes"+label)
	delete(m.values, "safe_backup_last_uploaded_bytes"+label)
	delete(m.values, "safe_backup_last_reused_bytes"+label)
}

func (a *App) refresh(ctx context.Context, c *config.Config) {
	for name := range c.Sources {
		a.refreshSource(ctx, c, name)
	}
	for _, receiver := range c.Receive {
		for _, remote := range receiver.Allow {
			a.refreshSource(ctx, c, strings.Replace(remote, "/", ".", 1))
		}
	}
}

func (a *App) refreshSource(ctx context.Context, c *config.Config, name string) {
	// Only accepted senders with a matching saved policy have a local history.
	source, ok := lookupSource(c, name)
	if !ok || source.To == "" {
		return
	}
	r, e := a.repository(ctx, c, source.To, nil)
	if e != nil {
		return
	}

	// Never hold a metrics or writer lock over the background read. A run,
	// review or newer refresh for this source supersedes its result.
	// A previous plan can reach this source after a reload moved it.
	a.mu.RLock()
	if !metricRoute(a.cfg, name, source) {
		a.mu.RUnlock()
		return
	}
	m := &a.metrics
	m.lock()
	m.generation[name]++
	generation := m.generation[name]
	m.mu.Unlock()
	a.mu.RUnlock()

	rows, held, _, e := readCheckedHistory(ctx, c, r, name)
	if e != nil {
		return
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if generation == m.generation[name] && metricRoute(a.cfg, name, source) {
		m.historyLocked(name, rows, len(held))
	}
}

// Manual checkpoints are replaced atomically. Watch the directory so idle
// sources cost one local stat per tick in total, even with embedded metrics.
// Recheck occasionally for coarse timestamps and failed history reads.
func (a *App) watchManualMetrics(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var plan *config.Config
	var modified, retry time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			c := a.activeConfig()
			dir, err := os.Stat(filepath.Join(c.Runtime.State, "manual"))
			if err != nil || c == plan && dir.ModTime().Equal(modified) && now.Before(retry) {
				continue
			}
			plan, modified, retry = c, dir.ModTime(), now.Add(time.Minute)
			for name, source := range c.Sources {
				completed, _, ok := readManual(c, name)
				if !ok {
					continue
				}
				if source.Parent != "" {
					a.manualParentMetric(name, source, completed)
					continue
				}
				m := &a.metrics
				m.mu.Lock()
				latest := m.latest[fmt.Sprintf("{source=%q}", name)]
				m.mu.Unlock()
				if completed.After(latest) {
					a.refreshSource(ctx, c, name)
				}
			}
		}
	}
}
