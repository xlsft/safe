package engine

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/event"
)

func TestReviewWriteFailure(t *testing.T) {
	for _, want := range []string{"completed", "held"} {
		t.Run(want, func(t *testing.T) {
			f := newArchive(t)
			held := want == "held"
			if held {
				must(t, os.WriteFile(f.dir+"/tree/item", []byte("x"), 0600))
			}
			var events []string
			f.opts.OnEvent = func(e event.Event) { events = append(events, e.Kind) }
			dir := f.Config().Runtime.State + "/.safe-verify"
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "PUT" && (strings.Contains(r.URL.Path, "/commits/") || strings.Contains(r.URL.Path, "/holds/")) {
					if err := os.Rename(dir, dir+"-saved"); err != nil {
						t.Error(err)
					}
					if err := os.WriteFile(dir, nil, 0600); err != nil {
						t.Error(err)
					}
				}
			})
			f.fault.Store(&h)
			got, err := f.Run(t.Context(), "web")
			f.fault.Store(nil)
			must(t, os.Remove(dir))
			must(t, os.Rename(dir+"-saved", dir))
			if err == nil || !strings.Contains(err.Error(), "receipt checkpoint failed") || errors.Is(err, ErrHeld) != held {
				t.Errorf("checkpoint error for %s: %v", want, err)
			}
			next, err := f.RunOccurrence(t.Context(), "web", got.Run)
			if next.ID == "" || next.ID != got.ID || (err != nil && !errors.Is(err, ErrHeld)) || errors.Is(err, ErrHeld) != held || strings.Join(events, ",") != want {
				t.Fatalf("replay %s -> %s, error %v, events %v", got.ID, next.ID, err, events)
			}
		})
	}
}
