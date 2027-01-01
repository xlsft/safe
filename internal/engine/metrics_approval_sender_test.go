package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xlsft/safe/event"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestObserveApprovalSender(t *testing.T) {
	c := senderSchedule(t, "1h")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		approved := start.Add(70 * time.Second)
		var events []string
		a, err := Open(t.Context(), c, Options{
			Forward: func(_ context.Context, q Offer, _ Capture) (repo.Snapshot, error) {
				snap := repo.Snapshot{Root: repo.Root{Run: q.Run, Uploaded: 4, Reused: 2}, LogicalBytes: 9, Completed: start}
				if q.Probe && time.Now().After(approved) {
					snap.Completed = approved
					return snap, nil
				}
				snap.Reason = "guard"
				return snap, ErrHeld
			},
			OnEvent: func(ev event.Event) { events = append(events, ev.Kind) },
		})
		must(t, err)
		defer a.Close()
		serveFor(t, a, 105*time.Second)
		if strings.Join(events, ",") != "held,expired,recovered" {
			t.Fatal(events)
		}
		text := metricsText(a)
		for _, want := range []string{
			fmt.Sprintf(`safe_backup_last_success_timestamp_seconds{source="system"} %g`, float64(approved.Unix())),
			`safe_backup_last_logical_bytes{source="system"} 9`,
			`safe_backup_last_uploaded_bytes{source="system"} 4`,
			`safe_backup_last_reused_bytes{source="system"} 2`,
			`safe_backup_runs_total{source="system",result="held"} 1`,
		} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("missing %q in %s", want, text)
			}
		}
		if strings.Count(text, "safe_backup_runs_total") != 1 {
			t.Fatal(text)
		}
	})
}

func TestObserveSenderProbeFreshness(t *testing.T) {
	c := senderSchedule(t, "1h")
	snap := repo.Snapshot{Root: repo.Root{Run: repo.Nonce()}, LogicalBytes: 9, Completed: time.Now()}
	a, err := Open(t.Context(), c, Options{
		Forward: func(context.Context, Offer, Capture) (repo.Snapshot, error) { return snap, nil },
	})
	must(t, err)
	defer a.Close()
	_, err = a.Probe(t.Context(), "system", snap.Run)
	must(t, err)
	snap.LogicalBytes = 3
	snap.Completed = snap.Completed.Add(-time.Nanosecond)
	_, err = a.Probe(t.Context(), "system", snap.Run)
	must(t, err)
	if text := metricsText(a); !strings.Contains(text, `safe_backup_last_logical_bytes{source="system"} 9`) {
		t.Fatal(text)
	}
	old := c.Sources["system"]
	next := old
	next.Parent = "other"
	c.Sources["system"] = next
	must(t, a.Reload(t.Context(), c))
	_, err = a.probe(t.Context(), c, "system", snap.Run, old)
	must(t, err)
	if text := metricsText(a); strings.Contains(text, "safe_backup_") {
		t.Fatal(text)
	}
}
