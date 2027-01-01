package network

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/engine"
)

func TestS3RescanReceiverResult(t *testing.T) {
	for _, mode := range []string{"truncated", "missing", "exhausted", "denied"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			events := make(chan event.Event, 3)
			vault, client, cfg, _ := commandPairWithReceiver(t, engine.Options{
				OnEvent: func(e event.Event) { events <- e },
			})
			scans := rescanSource(t, cfg, mode)
			app, err := engine.Open(ctx, cfg, engine.Options{Forward: client.Forward})
			must(t, err)
			defer app.Close()
			job, err := vault.queue("", Request{Source: "web/system"})
			must(t, err)
			sender := hub{app: app}
			must(t, sender.step(ctx, client))
			want, count, attempts := "failed", 0, int32(2)
			if mode == "truncated" || mode == "missing" {
				want, count = "completed", 1
			} else if mode == "denied" {
				attempts = 1
			}
			rows, err := vault.app.Snapshots(ctx, "archive", false)
			must(t, err)
			if scans.Load() != attempts || len(rows) != count || count == 1 && rows[0].Run != job.ID {
				t.Fatalf("scans=%d snapshots=%+v", scans.Load(), rows)
			}
			vault.Lock()
			result := vault.data.job("web/system")
			vault.Unlock()
			select {
			case got := <-events:
				if got.Source != "web.system" || got.Run != job.ID || got.Kind != want || len(events) != 0 || result.Result != want {
					t.Fatalf("result=%v, event=%v, extra events=%d, want one %s", result, got, len(events), want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("missing %s event", want)
			}
			w := httptest.NewRecorder()
			vault.app.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			const prefix = `safe_backup_runs_total{source="web.system",result=`
			if body := w.Body.String(); strings.Count(body, prefix) != 1 || !strings.Contains(body, prefix+fmt.Sprintf("%q} 1\n", want)) {
				t.Fatal(body)
			}
		})
	}
}
