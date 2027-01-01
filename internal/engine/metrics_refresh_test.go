package engine

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMetricsDelayedRefresh(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	delete(c.Sources, "files")
	var delayed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("prefix"), "/holds/") && delayed.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-release:
			case <-time.After(15 * time.Second):
				t.Error("refresh blocked publication")
			}
		}
	})
	f.fault.Store(&h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.refresh(ctx, c)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		<-done
		t.Fatal("refresh did not list holds")
	}
	latest, err := f.Run(ctx, "web")
	close(release)
	<-done
	must(t, err)
	checkSuccessGauges(t, f.App, latest)
	if text := metricsText(f.App); !strings.Contains(text, `safe_snapshots{source="web"} 1`) {
		t.Fatal(text)
	}
}

func TestMetricsIgnoreIncompleteHistory(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	latest, err := f.Run(ctx, "web")
	must(t, err)
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	restore := removeReceipt(t, r, latest, "commits")
	defer restore()
	f.refresh(ctx, c)
	checkSuccessGauges(t, f.App, latest)
}

func TestMetricsIgnorePreviousStore(t *testing.T) {
	f := newArchive(t)
	ctx, previous := t.Context(), f.Config()
	previous.Recovery = nil
	previous.Stores["extra"] = f.extraStore(t, "backup/").Stores["extra"]
	must(t, f.Init(ctx, "extra"))
	next := previous.Clone()
	source := next.Sources["web"]
	source.To = "extra"
	next.Sources["web"] = source
	must(t, f.Reload(ctx, next))
	latest, err := f.Run(ctx, "web")
	must(t, err)

	// A refresh for the previous plan can reach web after a slow source.
	f.refresh(ctx, previous)
	checkSuccessGauges(t, f.App, latest)
}
