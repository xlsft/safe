package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
)

// Each case uses a unique bucket. Intercept specific operations without
// replacing the SDK, repository format, or encryption.
type archive struct {
	*App
	dir             string
	online, offline *age.X25519Identity
	fault           atomic.Pointer[http.HandlerFunc]
}

// Archive fixtures intentionally edit the active plan to inject failures.
func (f *archive) Config() *config.Config { return f.activeConfig() }

func (f *archive) deny(method, match string) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == method && strings.Contains(r.URL.Path+r.URL.Query().Get("prefix"), match) {
			http.Error(w, "denied", 403)
		}
	})
	f.fault.Store(&h)
}

type interceptor struct {
	http.ResponseWriter
	handled bool
}

func (w *interceptor) WriteHeader(code int) { w.handled = true; w.ResponseWriter.WriteHeader(code) }
func newArchive(t *testing.T) *archive {
	t.Helper()
	endpoint := os.Getenv("SAFE_TEST_S3")
	if endpoint == "" {
		t.Skip("set SAFE_TEST_S3 to an isolated loopback S3 server")
	}
	u, e := url.Parse(endpoint)
	must(t, e)
	if u.Hostname() != "127.0.0.1" || u.Scheme != "http" || u.User != nil {
		t.Fatal("loopback required")
	}
	d := t.TempDir()
	f := &archive{dir: d}
	proxy := httputil.NewSingleHostReverseProxy(u)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := f.fault.Load(); h != nil {
			out := &interceptor{ResponseWriter: w}
			(*h)(out, r)
			if out.handled {
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{"AWS_CONFIG_FILE": d + "/aws", "AWS_SHARED_CREDENTIALS_FILE": d + "/none", "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_EC2_METADATA_DISABLED": "true", "AWS_ENDPOINT_URL_S3": srv.URL, "AWS_REGION": "us-east-1"} {
		t.Setenv(k, v)
	}
	write := func(name, text string) { must(t, os.WriteFile(d+"/"+name, []byte(text), 0600)) }
	write("aws", "[default]\nregion=us-east-1\naws_access_key_id=test\naws_secret_access_key=test\nendpoint_url="+srv.URL+"\n")
	f.online, e = age.GenerateX25519Identity()
	must(t, e)
	f.offline, e = age.GenerateX25519Identity()
	must(t, e)
	write("offline.pub", f.offline.Recipient().String())
	write("key", f.online.String())
	write("maintenance", `{"access_key_id":"maintenance","secret_access_key":"test"}`)
	must(t, os.Mkdir(d+"/tree", 0700))
	write("tree/item", "abc")
	name := "engine-" + repository.Nonce()
	write("safe.yaml", fmt.Sprintf(`runtime: {state: %[1]s/state, cache: %[1]s/cache}
keychain: {identity: %[1]s/unlock}
limits: {concurrency: 1, retries: 0}
stores:
  archive:
    s3: {profile: default, bucket: %[2]s, prefix: backup/}
    repository: {identity: {file: %[1]s/key}, block: 1MiB, deduplication: store}
    verify: {schedule: {every: 1h}, parts: 2}
recovery: {to: archive, recipient: %[1]s/offline.pub, keychain: true}
sources:
  web:
    server: {local: true, root: %[1]s/tree}
    schedule: {every: 1h}
    guard: {min_size: 3B}
    to: archive
    tags: 1
  files:
    s3: {profile: default, bucket: %[2]s, prefix: files/}
    schedule: {every: 1h}
    to: archive
`, d, name))
	c, e := config.Load(d + "/safe.yaml")
	must(t, e)
	ctx := t.Context()
	f.App, e = Open(ctx, c, Options{AllowHooks: true})
	must(t, e)
	t.Cleanup(func() { f.Close() })
	chain := secret.From(c)
	must(t, chain.Init())
	must(t, chain.Put("sample", []byte("test-value")))
	b, _, e := f.store(ctx, c, "archive", nil)
	must(t, e)
	_, e = b.API.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &name})
	must(t, e)
	key := "files/test"
	_, e = b.API.PutObject(ctx, &s3.PutObjectInput{Bucket: &name, Key: &key, Body: strings.NewReader("abc")})
	must(t, e)
	must(t, f.Init(ctx, "archive"))
	return f
}

// Load a variant through the same YAML path an operator would use.
func (f *archive) plan(t *testing.T, edit func(string) string) *config.Config {
	t.Helper()
	raw, e := os.ReadFile(f.dir + "/safe.yaml")
	must(t, e)
	path := f.dir + "/variant.yaml"
	must(t, os.WriteFile(path, []byte(edit(string(raw))), 0600))
	c, e := config.Load(path)
	must(t, e)
	return c
}

func (f *archive) extraStore(t *testing.T, prefix string) *config.Config {
	t.Helper()
	return f.plan(t, func(plan string) string {
		store := plan[strings.Index(plan, "  archive:"):strings.Index(plan, "recovery:")]
		extra := strings.Replace(strings.Replace(store, "archive:", "extra:", 1), "backup/", "extra/", 1)
		return strings.Replace(plan, store, strings.Replace(store, "backup/", prefix, 1)+extra, 1)
	})
}

func TestRecoverOnFreshMachine(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	key, e := f.ExportRecovery(ctx)
	must(t, e)
	id := strings.TrimSuffix(filepath.Base(key), ".age")
	dest := t.TempDir() + "/restored"
	reject(t, f.RecoverBundle(ctx, "archive", "broken", dest))
	reject(t, f.RecoverBundle(ctx, "archive", id, "relative"))
	reject(t, f.RecoverBundle(ctx, "unknown", id, dest))
	reject(t, f.RecoverBundle(ctx, "archive", strings.Repeat("0", 64), dest))
	reject(t, f.RecoverBundle(ctx, "archive", id, dest))
	must(t, os.Remove(c.Keychain.File))
	must(t, os.Remove(c.Keychain.Identity))
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
	must(t, f.RecoverBundle(ctx, "archive", id, dest))
	chain := secret.Chain{File: dest + "/keychain.age", Key: dest + "/private/safe.agekey"}
	value, e := chain.Resolve(config.Secret{Key: "sample"})
	must(t, e)
	if string(value) != "test-value" {
		t.Fatal("lost recovered key")
	}
	reject(t, f.RecoverBundle(ctx, "archive", id, dest))
	b, _, e := f.store(ctx, c, "archive", nil)
	must(t, e)
	bad := strings.Repeat("1", 64)
	must(t, b.Create(ctx, "v1/recovery/"+bad+".age", []byte("substituted")))
	reject(t, f.RecoverBundle(ctx, "archive", bad, t.TempDir()+"/new"))
	r, e := f.repository(ctx, c, "archive", nil)
	must(t, e)
	for _, raw := range []string{"invalid", `{"Plan":"YQ=="}`, fmt.Sprintf(`{"Plan":"YQ==","Stores":{"archive":%q}}`, r.ID)} {
		sealed, e := secret.Seal([]byte(raw), f.offline.Recipient())
		must(t, e)
		digest := fmt.Sprintf("%x", sha256.Sum256(sealed))
		must(t, b.Create(ctx, "v1/recovery/"+digest+".age", sealed))
		reject(t, f.RecoverBundle(ctx, "archive", digest, t.TempDir()+"/new"))
	}
}

func TestRecoveryPublicationFailures(t *testing.T) {
	f := newArchive(t)
	c, ctx := f.Config(), t.Context()
	failed := func() {
		t.Helper()
		key, e := f.ExportRecovery(ctx)
		if e == nil || key != "" {
			t.Fatal("unverified generation published")
		}
	}
	f.deny("PUT", "/recovery/")
	failed()
	f.deny("GET", "/recovery/")
	failed()
	substitute := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/recovery/") {
			w.WriteHeader(200)
			fmt.Fprint(w, "wrong")
		}
	})
	f.fault.Store(&substitute)
	failed()
	f.fault.Store(nil)
	must(t, os.Remove(c.Keychain.Identity))
	failed()
	must(t, os.Remove(c.Recovery.Recipient))
	failed()
	reject(t, f.Init(ctx, "archive"))
	must(t, os.WriteFile(c.Recovery.Recipient, []byte(f.online.Recipient().String()), 0600))
	reject(t, f.Init(ctx, "archive"))
	c.Recovery = nil
	failed()
	f.deny("GET", "store.json")
	reject(t, f.Init(ctx, "archive"))
}

func TestInvalidCredentials(t *testing.T) {
	f := newArchive(t)
	c, ctx := f.Config(), t.Context()
	st := c.Stores["archive"]
	st.S3.Credentials = config.Secret{File: f.dir + "/key"}
	c.Stores["archive"] = st
	reject(t, f.Init(ctx, "archive"))
	must(t, os.WriteFile(f.dir+"/key", []byte("invalid"), 0600))
	reject(t, f.Init(ctx, "archive"))
	must(t, os.Remove(f.dir+"/key"))
	reject(t, f.Init(ctx, "archive"))
	_, e := f.Plan(ctx, "web")
	reject(t, e)
	_, e = f.Run(ctx, "web")
	reject(t, e)
	_, e = f.Snapshots(ctx, "archive", false)
	reject(t, e)
	_, _, e = f.Lookup(ctx, "archive", "web@latest")
	reject(t, e)
	_, _, e = f.Lookup(ctx, "archive", "invalid")
	reject(t, e)
	reject(t, f.Review(ctx, "web", "id", false))
	reject(t, f.Verify(ctx, "archive", true))
	_, e = f.Prune(ctx, "archive", config.Secret{}, false)
	reject(t, e)
	f.refresh(ctx, c)
}

func TestCancelledWait(t *testing.T) {
	a := &App{global: limiter("1MB/s")}
	wait := a.wait(limiter("1MB/s"))
	must(t, wait(t.Context(), 1024))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reject(t, wait(ctx, 1<<20))
}

func TestNetworkRecoveryIsOffline(t *testing.T) {
	f := newArchive(t)
	c := f.Config()
	*c = *f.plan(t, func(plan string) string {
		return plan + "node: {name: vault, listen: ':8000'}\nreceive: {main: {to: archive, allow: [web/system, other/tree]}}\n"
	})
	_, e := networkInventory(c)
	must(t, e)
	file := filepath.Join(c.Runtime.State, "network", "registry.json")
	must(t, secret.Atomic(file, []byte("corrupt"), true))
	_, e = f.ExportRecovery(t.Context())
	reject(t, e)
	must(t, secret.Atomic(file, []byte(`{"Network":"demo","Members":{"id":{"Name":"web"}},"Invites":{"sensitive":true},"Jobs":{"sensitive":true}}`), false))
	path := policyPath(c, "web.system")
	must(t, secret.Atomic(path, []byte(`{"Tags":3}`), true))
	key, e := f.ExportRecovery(t.Context())
	must(t, e)
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
	dest := t.TempDir() + "/review"
	must(t, f.RecoverBundle(t.Context(), "archive", strings.TrimSuffix(filepath.Base(key), ".age"), dest))
	raw, e := os.ReadFile(dest + "/network-review.json")
	must(t, e)
	if !strings.Contains(string(raw), "web/system") || !strings.Contains(string(raw), "demo") || strings.Contains(string(raw), "sensitive") {
		t.Fatal("unexpected network inventory")
	}
	must(t, os.Chmod(path, 0644))
	_, e = networkInventory(c)
	reject(t, e)
	must(t, os.Chmod(file, 0644))
	_, e = networkInventory(c)
	reject(t, e)
}

func TestRecoveryRecipientBinding(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	replacement, e := age.GenerateX25519Identity()
	must(t, e)
	var writes atomic.Int32
	count := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/recovery/") {
			writes.Add(1)
		}
	})
	f.fault.Store(&count)
	for _, tc := range []struct {
		id   *age.X25519Identity
		want string
	}{{f.online, "independent recovery identity"}, {replacement, "recipient changed"}} {
		must(t, os.WriteFile(c.Recovery.Recipient, []byte(tc.id.Recipient().String()), 0600))
		key, e := f.ExportRecovery(ctx)
		if e == nil || !strings.Contains(e.Error(), tc.want) || key != "" {
			t.Fatalf("unexpected export %q: %v", key, e)
		}
	}
	must(t, os.WriteFile(c.Recovery.Recipient, []byte(f.offline.Recipient().String()), 0600))
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
	_, e = f.ExportRecovery(ctx)
	reject(t, e)
	must(t, os.WriteFile(f.dir+"/key", []byte(f.online.String()), 0600))
	// An extra store with no offline recipient must block the whole export.
	initial := *c
	*c = *f.extraStore(t, "backup/")
	st := c.Stores["extra"]
	b, id, e := f.store(ctx, c, "extra", nil)
	must(t, e)
	must(t, repository.Init(ctx, b, st, id.Recipient()))
	if _, e = f.ExportRecovery(ctx); e == nil || !strings.Contains(e.Error(), "without recovery") || writes.Load() != 0 {
		t.Fatalf("unexpected export for unbound store: %v, writes=%d", e, writes.Load())
	}
	*c = initial
	_, e = f.ExportRecovery(ctx)
	must(t, e)
}

func TestRecoveryInitPreflight(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	*c = *f.extraStore(t, "pending/")
	var writes atomic.Int32
	count := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/pending/") {
			writes.Add(1)
		}
	})
	f.fault.Store(&count)
	failed := func() {
		t.Helper()
		if e := f.Init(ctx, "archive"); e == nil || !strings.Contains(e.Error(), "prepare recovery") || writes.Load() != 0 {
			t.Fatalf("preflight: %v, writes=%d", e, writes.Load())
		}
	}
	failed()
	must(t, f.Init(ctx, "extra"))
	key := c.Keychain.Identity
	must(t, os.Rename(key, key+".saved"))
	failed()
	must(t, os.Rename(key+".saved", key))
	must(t, f.Init(ctx, "archive"))
	if writes.Load() != 3 {
		t.Fatalf("want envelope, descriptor and bundle, got %d writes", writes.Load())
	}
}

func TestRecoveryInitPublicationFailure(t *testing.T) {
	for _, tc := range []struct{ method, key string }{
		{"PUT", "/recovery/"}, {"GET", "/recovery/"}, {"PUT", "/store.json"},
	} {
		t.Run(tc.method+tc.key, func(t *testing.T) {
			f := newArchive(t)
			ctx, c := t.Context(), f.Config()
			*c = *f.plan(t, func(plan string) string { return strings.Replace(plan, "backup/", "pending/", 1) })
			f.deny(tc.method, tc.key)
			reject(t, f.Init(ctx, "archive"))
			f.fault.Store(nil)
			if _, err := f.repository(ctx, c, "archive", nil); !errors.Is(err, repository.ErrMissing) {
				t.Fatalf("repository visible after failed init: %v", err)
			}
			// Retry without deleting objects left by the failed attempt.
			var generation atomic.Value
			record := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "PUT" && strings.Contains(req.URL.Path, "/recovery/") {
					generation.Store(strings.TrimSuffix(filepath.Base(req.URL.Path), ".age"))
				}
			})
			f.fault.Store(&record)
			must(t, f.Init(ctx, "archive"))
			id, ok := generation.Load().(string)
			if !ok {
				t.Fatal("retry did not publish recovery bundle")
			}
			if err := f.Init(ctx, "archive"); !errors.Is(err, repository.ErrExists) || generation.Load() != id {
				t.Fatalf("duplicate init published a new generation: %v", err)
			}
			f.fault.Store(nil)
			must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
			must(t, f.RecoverBundle(ctx, "archive", id, t.TempDir()+"/recovered"))
		})
	}
}

func TestRecoveryRejectsMissingOrStaleEmbeddedPlan(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	original := *c
	for _, tc := range []struct {
		name   string
		config config.Config
	}{
		{"complete YAML", config.Config{Stores: c.Stores, Sources: c.Sources, Recovery: c.Recovery, Runtime: c.Runtime, Keychain: c.Keychain, Limits: c.Limits}},
		{"stale", original},
	} {
		*c = tc.config
		c.Limits.Concurrency++
		if key, e := f.ExportRecovery(ctx); key != "" || e == nil || !strings.Contains(e.Error(), tc.name) {
			t.Fatalf("unexpected result for %s: %q, %v", tc.name, key, e)
		}
	}
}
