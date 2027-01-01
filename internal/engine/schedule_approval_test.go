package engine

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/schedule"
)

func TestSchedulerReplayApprovedHold(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	c.Recovery = nil
	delete(c.Sources, "files")
	st := c.Stores["archive"]
	st.Verify = nil
	c.Stores["archive"] = st
	s := c.Sources["web"]
	s.Schedule.Every = "1m"
	s.Limits.Timeout = "1m"
	c.Sources["web"] = s
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	due := time.Now().Add(-55 * time.Second)
	_, e := schedule.Load(c, "run-web", s.Schedule, due)
	must(t, e)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	a, e := Open(t.Context(), c, Options{OnEvent: func(ev event.Event) {
		if ev.Kind == "held" {
			cancel()
		}
	}})
	must(t, e)
	must(t, a.Serve(ctx))
	must(t, a.Close())
	j, e := schedule.Load(c, "run-web", s.Schedule, time.Now())
	must(t, e)
	held, e := f.Snapshots(t.Context(), "archive", true)
	must(t, e)
	if len(held) != 1 || held[0].Run != j.ID() || !held[0].Completed.Before(due.Add(time.Minute)) {
		t.Fatal(j, held)
	}
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("new content"), 0600))
	time.Sleep(time.Until(due.Add(time.Minute)))
	must(t, f.Review(t.Context(), "web", held[0].ID, true))
	a, e = Open(t.Context(), c, Options{})
	must(t, e)
	defer a.Close()
	serveFor(t, a, 4*time.Second)
	rows, e := f.Snapshots(t.Context(), "archive", false)
	must(t, e)
	j, e = schedule.Load(c, "run-web", s.Schedule, time.Now())
	must(t, e)
	if len(rows) != 2 || rows[0].Bytes != 11 || !j.Next.Equal(due.Add(2*time.Minute)) {
		t.Fatalf("receipts=%v next=%v", rows, j.Next.Sub(due))
	}
}
