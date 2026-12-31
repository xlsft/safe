package engine

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPlanChecksSourceBucketAndProfile(t *testing.T) {
	f := newArchive(t)
	plan := func(profile, bucket, prefix string) (Plan, error) {
		c := f.Config()
		s := c.Sources["files"]
		input := *s.S3
		input.Profile, input.Bucket, input.Prefix = profile, bucket, prefix
		s.S3 = &input
		c.Sources["files"] = s
		app, err := Open(t.Context(), c, Options{})
		must(t, err)
		defer app.Close()
		return app.Plan(t.Context(), "files")
	}
	bucket := f.Config().Sources["files"].S3.Bucket
	_, err := plan("missing", bucket, "files/")
	reject(t, err)
	_, err = plan("default", bucket+"-absent", "files/")
	reject(t, err)
	f.deny("GET", "files/")
	_, err = plan("default", bucket, "files/")
	reject(t, err)

	var lists atomic.Int32
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Has("list-type") {
			lists.Add(1)
			if q.Get("max-keys") != "1" || !strings.HasPrefix(q.Get("prefix"), "files/") {
				t.Errorf("unbounded source probe %s", r.URL)
			}
		}
		if r.Method != "GET" || strings.Contains(r.URL.Path, "/files/") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	f.fault.Store(&h)
	for _, prefix := range []string{"files/", "files/empty/"} {
		got, err := plan("default", bucket, prefix)
		must(t, err)
		if got.Repository == "" || got.Store != "archive" {
			t.Fatal(got)
		}
	}
	if lists.Load() != 2 {
		t.Fatalf("got %d source requests for two plans", lists.Load())
	}
}
