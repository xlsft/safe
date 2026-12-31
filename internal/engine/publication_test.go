package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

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

func TestApprovalPinsCurrentPlanAtPublication(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("xy"), 0600))
	held, err := f.Run(ctx, "web")
	if !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	next := f.plan(t, func(s string) string {
		return strings.Replace(s, "root: "+f.dir+"/tree", "root: "+f.dir, 1)
	})
	entered, release := make(chan struct{}), make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/blocks/") {
			f.fault.Store(nil)
			close(entered)
			<-release
		}
	})
	f.fault.Store(&h)
	result := make(chan error, 1)
	go func() { result <- f.Review(ctx, "web", held.ID, true) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("review did not read the candidate")
	}
	err = f.Reload(ctx, next)
	close(release)
	must(t, err)
	reject(t, <-result)
	rows, err := f.Snapshots(ctx, "archive", false)
	must(t, err)
	if len(rows) != 0 {
		t.Fatal("published under stale source selection")
	}

	must(t, f.Reload(ctx, f.plan(t, func(s string) string { return s })))
	check := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/commits/") && f.mu.TryLock() {
			f.mu.Unlock()
			t.Error("reload can race the receipt write")
		}
	})
	f.fault.Store(&check)
	must(t, f.Review(ctx, "web", held.ID, true))
}

func TestLostReceiptAckAfterCancellation(t *testing.T) {
	for _, kind := range []string{"commits", "holds", "unconfirmed"} {
		t.Run(kind, func(t *testing.T) {
			f := newArchive(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			u, err := url.Parse(os.Getenv("SAFE_TEST_S3"))
			must(t, err)
			proxy := httputil.NewSingleHostReverseProxy(u)
			path := "/commits/"
			if kind == "holds" {
				path = "/holds/"
				must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
			}
			var events []string
			f.opts.OnEvent = func(ev event.Event) { events = append(events, ev.Kind) }
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, path) {
					return
				}
				if r.Method == "GET" && ctx.Err() != nil && kind == "unconfirmed" {
					w.WriteHeader(http.StatusForbidden)
				}
				if r.Method != "PUT" {
					return
				}
				out := httptest.NewRecorder()
				proxy.ServeHTTP(out, r)
				if out.Code != http.StatusOK {
					t.Errorf("receipt not stored: %d", out.Code)
				}
				cancel()
				w.WriteHeader(http.StatusGatewayTimeout)
			})
			f.fault.Store(&h)
			snap, err := f.Run(ctx, "web")
			f.fault.Store(nil)
			switch kind {
			case "commits":
				must(t, err)
				if strings.Join(events, ",") != "completed" {
					t.Fatal(events)
				}
			case "holds":
				if !errors.Is(err, ErrHeld) || strings.Join(events, ",") != "held" {
					t.Fatal(events, err)
				}
			case "unconfirmed":
				if !errors.Is(err, ErrUnconfirmed) || len(events) != 0 {
					t.Fatal(events, err)
				}
			}
			rows, err := f.Snapshots(t.Context(), "archive", kind == "holds")
			must(t, err)
			if len(rows) != 1 || rows[0].ID != snap.ID || rows[0].Run != snap.Run {
				t.Fatal("unexpected stored receipt", rows)
			}
		})
	}
}

func TestReviewRefreshesHistoryMetrics(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
	for _, approve := range []bool{false, true} {
		held, err := f.Run(ctx, "web")
		if !errors.Is(err, ErrHeld) {
			t.Fatal(err)
		}
		must(t, f.Review(ctx, "web", held.ID, approve))
		rr := httptest.NewRecorder()
		f.Metrics().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
		want := "0"
		if approve {
			want = "1"
		}
		body := rr.Body.String()
		if !strings.Contains(body, "safe_holds{source=\"web\"} 0\n") ||
			!strings.Contains(body, "safe_snapshots{source=\"web\"} "+want+"\n") ||
			approve == strings.Contains(body, "safe_backup_last_success_timestamp_seconds{source=\"web\"} 0\n") {
			t.Fatalf("stale metrics after approve=%v: %s", approve, body)
		}
	}
}
