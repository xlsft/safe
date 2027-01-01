package network

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
)

func rescanSource(t *testing.T, cfg *config.Config, mode string) *atomic.Int32 {
	t.Helper()
	endpoint, err := url.Parse(os.Getenv("SAFE_TEST_S3"))
	must(t, err)
	store := httputil.NewSingleHostReverseProxy(endpoint)
	var scans atomic.Int32
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/fixture/") && r.URL.Path != "/fixture" {
			store.ServeHTTP(w, r)
			return
		}
		if r.URL.Query().Has("list-type") {
			scans.Add(1)
			fmt.Fprint(w, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>file</Key></Contents></ListBucketResult>")
			return
		}
		if mode == "denied" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if mode == "missing" && scans.Load() == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"original"`)
		w.Header().Set("Content-Length", "3")
		if r.Method == "GET" {
			if mode == "exhausted" || scans.Load() == 1 {
				fmt.Fprint(w, "x")
				return
			}
			fmt.Fprint(w, "abc")
		}
	}))
	t.Cleanup(src.Close)
	t.Setenv("AWS_ENDPOINT_URL_S3", src.URL)
	s := cfg.Sources["system"]
	s.Server = nil
	s.S3 = &config.S3{Profile: "default", Bucket: "fixture"}
	s.Limits.Retries = new(1)
	cfg.Sources["system"] = s
	return &scans
}

func TestS3RescanNewStream(t *testing.T) {
	vault, client, cfg, _ := commandPair(t)
	scans := rescanSource(t, cfg, "truncated")
	app, err := engine.Open(t.Context(), cfg, engine.Options{Forward: client.Forward})
	must(t, err)
	defer app.Close()
	job, err := vault.queue("", Request{Source: "web/system"})
	must(t, err)
	sender := hub{app: app}
	must(t, sender.step(t.Context(), client))
	rows, err := vault.app.Snapshots(t.Context(), "archive", false)
	must(t, err)
	if scans.Load() != 2 || len(rows) != 1 || rows[0].Run != job.ID || rows[0].Count != 1 || rows[0].Bytes != 3 {
		t.Fatalf("scans=%d snapshots=%+v", scans.Load(), rows)
	}
}
