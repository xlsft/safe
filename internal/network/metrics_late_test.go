package network

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/engine"
)

// The first run publishes but loses its reply. Its probe must count the
// completion without overwriting the gauges for a newer publication.
func TestMetricsLateCommandReceipt(t *testing.T) {
	ctx := t.Context()
	v, cl, c, _ := commandPair(t)
	j, err := v.queue("", Request{Source: "web/system", Action: "run"})
	must(t, err)
	tr := cl.http.Transport
	cl.http.Transport = fixture(func(r *http.Request) (*http.Response, error) {
		var q Request
		must(t, decode(r.Header.Get("X-Safe"), &q))
		res, e := tr.RoundTrip(r)
		if e == nil && q.Action == "command" {
			res.Body = &droppedReply{ReadCloser: res.Body}
		}
		return res, e
	})
	a, err := engine.Open(ctx, c, engine.Options{AllowHooks: true, Forward: cl.Forward})
	must(t, err)
	defer a.Close()
	sender := hub{app: a}
	must(t, sender.step(ctx, cl))
	must(t, os.WriteFile(c.Sources["system"].Server.Root+"/file", []byte("newer contents"), 0600))
	latest, err := a.Run(ctx, "system")
	must(t, err)
	rows, err := v.app.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(rows) != 2 || rows[1].Run != j.ID || rows[0].ID != latest.ID {
		t.Fatal(rows)
	}
	must(t, sender.step(ctx, cl))
	w := httptest.NewRecorder()
	a.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for key, value := range map[string]int64{
		`runs_total{source="system",result="completed"}`:  2,
		`last_success_timestamp_seconds{source="system"}`: latest.Completed.Unix(),
		`last_logical_bytes{source="system"}`:             latest.LogicalSize(),
		`last_uploaded_bytes{source="system"}`:            latest.Uploaded,
		`last_reused_bytes{source="system"}`:              latest.Reused,
	} {
		line := fmt.Sprintf("safe_backup_%s %g\n", key, float64(value))
		if !strings.Contains(w.Body.String(), line) {
			t.Errorf("missing %q in %s", line, w.Body.String())
		}
	}
}
