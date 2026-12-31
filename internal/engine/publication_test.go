package engine

import (
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
)

func TestReplayAfterReviewOrRetirement(t *testing.T) {
	for _, decision := range []string{"rejected", "approved", "retired"} {
		t.Run(decision, func(t *testing.T) {
			f := newArchive(t)
			ctx := t.Context()
			write := func(data string) { must(t, os.WriteFile(f.dir+"/tree/item", []byte(data), 0600)) }
			if decision != "retired" {
				write("x")
			}
			first, err := f.Run(ctx, "web")
			if decision == "retired" {
				must(t, err)
				_, err = f.Run(ctx, "web")
				must(t, err)
				must(t, f.Verify(ctx, "archive", true))
				retired, err := f.Prune(ctx, "archive", config.Secret{File: f.dir + "/maintenance"}, true)
				must(t, err)
				if len(retired) != 1 || retired[0].ID != first.ID {
					t.Fatal("wrong snapshot retired")
				}
				write("x")
			} else {
				if !errors.Is(err, ErrHeld) {
					t.Fatal(err)
				}
				must(t, f.Review(ctx, "web", first.ID, decision == "approved"))
				write("corrected")
			}
			got, err := f.RunOccurrence(ctx, "web", first.Run)
			if got.ID != first.ID || (err == nil) != (decision == "approved") || errors.Is(err, ErrHeld) {
				t.Fatalf("replay changed %s receipt %s to %s (%v)", decision, first.ID, got.ID, err)
			}
			holds, err := f.Snapshots(ctx, "archive", true)
			must(t, err)
			if len(holds) != 0 {
				t.Fatal("replay created a hold")
			}
		})
	}
}

func TestReplayDoesNotRepeatTerminalEvent(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	var events []string
	f.opts.OnEvent = func(ev event.Event) { events = append(events, ev.Kind) }
	done, err := f.Run(ctx, "web")
	must(t, err)
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	_, err = f.RunOccurrence(ctx, "web", done.Run)
	must(t, err)
	_, err = f.RunOccurrence(ctx, "web", held.Run)
	if !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	must(t, f.Review(ctx, "web", held.ID, false))
	_, err = f.RunOccurrence(ctx, "web", held.Run)
	reject(t, err)
	if strings.Join(events, ",") != "completed,held" {
		t.Errorf("duplicate terminal events: %v", events)
	}
	rr := httptest.NewRecorder()
	f.Metrics().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	for _, kind := range []string{"completed", "held"} {
		if !strings.Contains(rr.Body.String(), "safe_backup_runs_total{source=\"web\",result=\""+kind+"\"} 1\n") {
			t.Fatalf("replay counted as new run: %s", rr.Body)
		}
	}
}
