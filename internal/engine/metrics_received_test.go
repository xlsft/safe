package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
)

func TestMetricsRestoreReceivedHistory(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	src := c.Sources["web"]
	src.Parent, src.To = "backup", ""
	c.Sources = nil
	c.Recovery = nil
	c.Node = &config.Node{Name: "vault", Listen: "127.0.0.1:7443"}
	c.Receive = map[string]config.Receiver{"backup": {To: "archive", Allow: []string{"gitlab/web", "gitlab/unused"}, Concurrency: 1}}
	receiver, err := Open(ctx, c, Options{})
	must(t, err)
	snap, err := receiver.Receive(ctx, "gitlab", "device", offer("web", repo.Nonce(), src), func(add server.Sink) error {
		return f.capture(ctx, c, "web", src, add)
	})
	must(t, err)
	must(t, receiver.Close())
	restarted, err := Open(ctx, c, Options{})
	must(t, err)
	defer restarted.Close()
	restarted.refresh(ctx, restarted.Config())
	body := metricsText(restarted)
	for key, value := range map[string]int64{
		"snapshots": 1, "holds": 0,
		"backup_last_success_timestamp_seconds": snap.Completed.Unix(),
		"backup_last_logical_bytes":             snap.LogicalSize(),
		"backup_last_uploaded_bytes":            snap.Uploaded,
		"backup_last_reused_bytes":              snap.Reused,
	} {
		line := fmt.Sprintf("safe_%s{source=%q} %g\n", key, "gitlab.web", float64(value))
		if !strings.Contains(body, line) {
			t.Errorf("missing %q in %s", line, body)
		}
	}
	if strings.Contains(body, "gitlab.unused") || strings.Contains(body, "safe_backup_runs_total") {
		t.Fatal(body)
	}
}
