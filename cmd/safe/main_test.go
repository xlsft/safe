package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/share"
	"github.com/xlsft/safe/internal/transport/s3client"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func invoke(t *testing.T, args ...string) []byte {
	t.Helper()
	b := new(bytes.Buffer)
	must(t, run(t.Context(), args, b))
	return b.Bytes()
}
func rejected(t *testing.T, args ...string) {
	t.Helper()
	if e := run(t.Context(), args, io.Discard); e == nil {
		t.Errorf("accepted %v", args)
	}
}
func stdin(t *testing.T, input string) {
	t.Helper()
	orig := os.Stdin
	r, w, e := os.Pipe()
	must(t, e)
	_, e = io.WriteString(w, input)
	must(t, e)
	must(t, w.Close())
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = orig; r.Close() })
}
func TestLocalCommands(t *testing.T) {
	d := t.TempDir()
	t.Chdir(d)
	if !bytes.Contains(invoke(t), []byte("safe COMMAND")) {
		t.Fatal("missing help")
	}
	if strings.TrimSpace(string(invoke(t, "version"))) != version {
		t.Fatal("bad version")
	}
	rejected(t, "keygen")
	rejected(t, "validate")
	rejected(t, "validate", "--invalid")
	pub := invoke(t, "keygen", "--out", "id")
	if !bytes.HasPrefix(pub, []byte("age1")) {
		t.Fatal("not a recipient")
	}
	rejected(t, "keygen", "--out", "id")
	plan := fmt.Sprintf(`runtime: {state: %s/state, cache: %s/cache}
keychain: {identity: %s/unlock}
stores: {test: {s3: {bucket: example, profile: default}, repository: {identity: {key: test}}}}
sources: {test: {server: {local: true}, to: test, schedule: {every: 1h}}}
`, d, d, d)
	must(t, os.WriteFile("safe.yaml", []byte(plan), 0600))
	if !bytes.Contains(invoke(t, "validate"), []byte("sources")) {
		t.Fatal("missing source count")
	}
	must(t, os.WriteFile("broken.yaml", []byte("stores: ["), 0600))
	rejected(t, "validate", "broken.yaml")
	rejected(t, "validate", "-c", "safe.yaml", "extra.yaml")
	rejected(t, "validate", "-c", "broken.yaml")
	invoke(t, "validate", "-c", "safe.yaml")
	rejected(t, "unknown")
	rejected(t, "keychain", "list")
	rejected(t, "keychain", "other")
	rejected(t, "keychain", "put", "BAD")
	rejected(t, "restore", "test", "id")
	rejected(t, "shares")
	rejected(t, "cleanup", "test")
	invoke(t, "keychain", "init")
	stdin(t, "private-value")
	invoke(t, "keychain", "put", "name")
	if string(invoke(t, "keychain", "list")) != "[\"name\"]\n" {
		t.Fatal("unexpected key list")
	}
	stdin(t, "broken")
	rejected(t, "read")
}
func setupS3(t *testing.T) string {
	t.Helper()
	endpoint := os.Getenv("SAFE_TEST_S3")
	if endpoint == "" {
		t.Skip("requires loopback S3")
	}
	u, e := url.Parse(endpoint)
	must(t, e)
	if u.Hostname() != "127.0.0.1" || u.Scheme != "http" {
		t.Fatal("loopback required")
	}
	// Unix socket addresses must fit sockaddr_un on macOS as well as Linux.
	d, e := os.MkdirTemp("/tmp", "safe-")
	must(t, e)
	t.Cleanup(func() { os.RemoveAll(d) })
	t.Chdir(d)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", d+"/aws")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", d+"/none")
	must(t, os.WriteFile("aws", []byte("[default]\nregion=us-east-1\naws_access_key_id=test\naws_secret_access_key=test\nendpoint_url="+endpoint+"\n"), 0600))
	bucket := "safe-test-" + repository.Nonce()
	b, e := s3client.New(t.Context(), config.S3{Profile: "default"}, nil)
	must(t, e)
	_, e = b.API.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &bucket})
	must(t, e)
	invoke(t, "keygen", "--out", "key")
	pub := invoke(t, "keygen", "--out", "offline")
	must(t, os.WriteFile("public", pub, 0600))
	must(t, os.Mkdir("source", 0700))
	must(t, os.WriteFile("source/item", []byte("red"), 0600))
	plan := fmt.Sprintf(`runtime: {state: %[1]s/state, cache: %[1]s/cache, log: {format: text}}
share: {sources: [web], url: https://download.example.org, ttl: 1h}
stores:
  archive:
    s3: {profile: default, bucket: %[2]s}
    repository: {identity: {file: %[1]s/key}, block: 1MiB}
    verify: {schedule: {cron: "0 2 * * *"}, parts: 2}
recovery: {to: archive, recipient: %[1]s/public}
sources:
  web:
    server: {local: true, root: %[1]s/source}
    guard: {min_size: 3B}
    schedule: {cron: "0 3 * * *"}
    tags: 1
    to: archive
`, d, bucket)
	must(t, os.WriteFile("safe.yaml", []byte(plan), 0600))
	invoke(t, "init", "archive")
	return d
}
func TestCLIHistory(t *testing.T) {
	d := setupS3(t)
	invoke(t, "plan", "web")
	var a safe.Snapshot
	must(t, json.Unmarshal(invoke(t, "run", "web"), &a))
	invoke(t, "run", "web")
	var rows []safe.Snapshot
	must(t, json.Unmarshal(invoke(t, "snapshots", "archive"), &rows))
	if len(rows) != 2 || rows[1].Tag != "" || rows[0].Tag == "" {
		t.Fatal("tag window")
	}
	must(t, os.WriteFile("source/item", []byte("x"), 0600))
	for _, action := range []string{"approve", "reject"} {
		rejected(t, "run", "web")
		must(t, json.Unmarshal(invoke(t, "holds", "archive"), &rows))
		if len(rows) != 1 || rows[0].Reason != "min_size" {
			t.Fatal(rows)
		}
		invoke(t, action, "web", rows[0].ID)
	}
	rejected(t, "prune", "archive", "--apply")
	invoke(t, "verify", "archive")
	invoke(t, "verify", "archive")
	invoke(t, "verify", "archive", "--full")
	must(t, json.Unmarshal(invoke(t, "prune", "archive"), &rows))
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	invoke(t, "restore", "archive", a.ID, "--into", d+"/restored")
	b, e := os.ReadFile("restored/item")
	must(t, e)
	if string(b) != "red" {
		t.Fatal("restore mismatch")
	}
	var key string
	must(t, json.Unmarshal(invoke(t, "recovery-export"), &key))
	must(t, os.Rename("offline", "key"))
	invoke(t, "recover", "archive")
	rejected(t, "recover", "archive", "--bundle", "", "--into", d+"/empty")
	rejected(t, "recover", "archive", "--into", d+"/empty")
	rejected(t, "recover", "archive", a.ID, "--bundle", key, "--into", d+"/ambiguous")
	invoke(t, "recover", "archive", "--bundle", key, "--into", d+"/whole-path")
	invoke(t, "recover", "archive", "--bundle", strings.TrimSuffix(filepath.Base(key), ".age"), "--into", d+"/config")
	must(t, os.WriteFile("maintenance", []byte(`{"access_key_id":"test-cleanup","secret_access_key":"test"}`), 0600))
	invoke(t, "prune", "archive", "--apply", "--maintenance-file", d+"/maintenance")
	must(t, json.Unmarshal(invoke(t, "snapshots", "archive"), &rows))
	if len(rows) != 1 {
		t.Fatal("retirement failed")
	}
}
func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("service did not become ready")
}
func TestCLIDownload(t *testing.T) {
	d := setupS3(t)
	invoke(t, "run", "web")
	old := slog.Default()
	defer slog.SetDefault(old)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 2)
	go func() { done <- run(ctx, []string{"serve"}, io.Discard) }()
	workers := 1
	defer func() {
		stop()
		for range workers {
			select {
			case e := <-done:
				must(t, e)
			case <-time.After(10 * time.Second):
				t.Fatal("failed shutdown")
			}
		}
	}()
	waitFor(t, func() bool { return run(ctx, []string{"shares"}, io.Discard) == nil })
	rejected(t, "share", "web@latest")
	rejected(t, "share", "web@latest", "--all", "--ttl", "2h")
	rejected(t, "share", "bad@latest", "--all")
	rejected(t, "share", "web@latest", "--path", "/absent")
	var issued share.Issued
	must(t, json.Unmarshal(invoke(t, "share", "web@latest", "--path", "/item", "--ttl", "10m"), &issued))
	if bytes.Contains(invoke(t, "shares"), []byte(issued.Secret)) {
		t.Fatal("leaked secret")
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	addr := l.Addr().String()
	l.Close()
	workers++
	go func() {
		done <- run(ctx, []string{"gateway", "--socket", d + "/state/gateway/safe.sock", "--listen", addr}, io.Discard)
	}()
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	origin, token, _ := strings.Cut(issued.Link, "/#")
	base := "http://" + addr
	waitFor(t, func() bool {
		r, e := client.Get(base)
		if e != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200 && r.Header.Get("Content-Security-Policy") != ""
	})
	req, e := http.NewRequest("POST", base+"/claim", strings.NewReader(url.Values{"token": {token}, "code": {issued.Secret}}.Encode()))
	must(t, e)
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, e := client.Do(req)
	must(t, e)
	res.Body.Close()
	if res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	get := func(status int) []byte {
		q, e := http.NewRequest("GET", base+res.Header.Get("Location"), nil)
		must(t, e)
		q.AddCookie(res.Cookies()[0])
		r, e := client.Do(q)
		must(t, e)
		defer r.Body.Close()
		if r.StatusCode != status {
			t.Fatal(r.StatusCode)
		}
		b, e := io.ReadAll(r.Body)
		must(t, e)
		return b
	}
	tr := tar.NewReader(bytes.NewReader(get(200)))
	hdr, e := tr.Next()
	must(t, e)
	if hdr.Name != "item" {
		t.Fatal(hdr)
	}
	invoke(t, "revoke", issued.Grant.ID)
	get(403)
	rejected(t, "revoke", issued.Grant.ID)
}

func TestRevokeDashGrantID(t *testing.T) {
	// Keep the Unix socket path short enough for macOS.
	d, err := os.MkdirTemp("/tmp", "safe-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	t.Chdir(d)
	must(t, os.Mkdir("operator", 0700))
	l, err := net.Listen("unix", "operator/safe.sock")
	must(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q share.Request
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Action != "revoke" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		io.WriteString(w, q.ID)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	plan := []byte("node: {name: web, network: demo}\nruntime: {state: " + d + "}\n")
	must(t, os.WriteFile("safe.yaml", plan, 0600))
	const other = "-file0123456789_"
	must(t, os.WriteFile(other, plan, 0600))
	for _, id := range []string{"-abcDEF01234567_", "--bcDEF01234567_", "---cDEF01234567_"} {
		for _, args := range [][]string{{"revoke", id}, {"revoke", "--", id}, {"revoke", "-c", other, id}, {"revoke", id, "-c", other}} {
			if got := string(invoke(t, args...)); got != id {
				t.Errorf("%v: got ID %q, want %q", args, got, id)
			}
		}
	}
	rejected(t, "revoke", "--invalid")
}
