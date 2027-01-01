package engine

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

// The first scan has already stored an entry that disappears before retry.
func TestS3CaptureRescan(t *testing.T) {
	for _, tc := range []struct {
		failure              string
		retries, scans, gets int
		success              bool
	}{
		{"changed", 2, 2, 2, true},
		{"truncated", 2, 2, 2, true},
		{"missing", 2, 2, 1, true},
		{"busy", 2, 1, 2, true},
		{"disabled", 0, 1, 1, false},
		{"exhausted", 2, 3, 3, false},
		{"denied", 2, 1, 1, false},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			f := newArchive(t)
			c := f.Config()
			s := c.Sources["files"]
			s.Limits.Retries = &tc.retries
			c.Sources["files"] = s
			var scans, gets atomic.Int32
			handle := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("prefix") == "files/" {
					w.WriteHeader(200)
					fmt.Fprint(w, "<ListBucketResult><IsTruncated>false</IsTruncated>")
					if scans.Add(1) == 1 {
						fmt.Fprint(w, "<Contents><Key>files/stale</Key></Contents>")
					}
					fmt.Fprint(w, "<Contents><Key>files/test</Key></Contents></ListBucketResult>")
					return
				}
				if !strings.HasPrefix(r.URL.Path, "/"+s.S3.Bucket+"/files/") {
					return
				}
				stale := strings.HasSuffix(r.URL.Path, "/stale")
				tag := fmt.Sprintf(`"v%d"`, scans.Load())
				if !stale && r.Method == "HEAD" && tc.failure == "missing" && scans.Load() == 1 {
					w.WriteHeader(404)
					return
				}
				if !stale && r.Method == "GET" {
					if r.Header.Get("If-Match") != tag {
						t.Error("missing fresh precondition")
					}
					if gets.Add(1) == 1 || tc.failure == "exhausted" {
						switch tc.failure {
						case "changed", "exhausted", "disabled":
							w.WriteHeader(412)
							fmt.Fprint(w, "<Error><Code>PreconditionFailed</Code></Error>")
							return
						case "busy":
							w.WriteHeader(503)
							fmt.Fprint(w, "<Error><Code>ServiceUnavailable</Code></Error>")
							return
						case "denied":
							w.WriteHeader(403)
							return
						case "truncated":
							w.Header().Set("Content-Length", "3")
							w.WriteHeader(200)
							fmt.Fprint(w, "x")
							return
						}
					}
				}
				w.Header().Set("ETag", tag)
				w.Header().Set("Content-Length", "3")
				w.WriteHeader(200)
				if r.Method == "GET" {
					fmt.Fprint(w, "new")
				}
			})
			f.fault.Store(&handle)
			ctx := t.Context()
			snap, err := f.Run(ctx, "files")
			if (err == nil) != tc.success || int(scans.Load()) != tc.scans || int(gets.Load()) != tc.gets {
				t.Fatalf("scans=%d gets=%d err=%v", scans.Load(), gets.Load(), err)
			}
			if !tc.success {
				rows, e := f.Snapshots(ctx, "archive", false)
				must(t, e)
				if len(rows) != 0 {
					t.Fatalf("published failed scan: %v", rows)
				}
				return
			}
			want := int64(1)
			if tc.failure == "busy" {
				want = 2
			}
			if snap.Prefix != "files/" || snap.Count != want {
				t.Fatalf("unexpected snapshot: %+v", snap)
			}
			r, e := f.repository(ctx, c, "archive", nil)
			must(t, e)
			must(t, r.Each(ctx, snap, func(v repo.Entry, rd io.Reader) error {
				b, err := io.ReadAll(rd)
				if string(b) != "new" || tc.failure != "busy" && string(v.Path) != "files/test" {
					t.Errorf("stale data: %q %q", v.Path, b)
				}
				return err
			}))
		})
	}
}
