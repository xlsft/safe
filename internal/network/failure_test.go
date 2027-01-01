package network

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/share"
)

func TestLocalBoundaries(t *testing.T) {
	c := plan(t, "node: {name: test, listen: '127.0.0.1:7543'}")
	occupied, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	defer occupied.Close()
	c.Node.Listen = occupied.Addr().String()
	a, e := engine.Open(t.Context(), c, engine.Options{})
	must(t, e)
	defer a.Close()
	d := dir(c)
	must(t, os.MkdirAll(d, 0700))
	identity := filepath.Join(d, "identity")
	must(t, os.WriteFile(identity, nil, 0600))
	reject(t, Serve(t.Context(), a))
	must(t, os.Remove(identity))
	file := filepath.Join(d, "registry.json")
	must(t, os.WriteFile(file, nil, 0600))
	_, e = openHub(a, nil)
	reject(t, e)
	must(t, os.Remove(file))
	h, e := openHub(a, share.New(a))
	must(t, e)
	_, e = h.local(t.Context(), Request{Action: "join", Token: "bad"})
	reject(t, e)
	_, e = h.membership("remote", Request{Action: "create"})
	reject(t, e)
	_, e = h.membership("", Request{Action: "invalid"})
	reject(t, e)
	_, e = h.membership("", Request{Action: "invite", TTL: time.Hour, Role: "node"})
	reject(t, e)
	sock := filepath.Join(d, "control.sock")
	must(t, os.WriteFile(sock, nil, 0600))
	reject(t, h.serve(t.Context()))
	must(t, os.Remove(sock))
	l, e := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	must(t, e)
	l.SetUnlinkOnClose(false)
	l.Close()
	reject(t, h.serve(t.Context()))
	must(t, os.WriteFile(d+"/parent", []byte(encode(Profile{})), 0600))
	must(t, os.Remove(identity))
	_, e = parent(c)
	reject(t, e)
	_, e = Activate(t.Context(), encode(Ticket{Role: "node", Secret: "x", Name: "a"}), "", NewIdentity(), c.Node)
	reject(t, e)
	_, e = Activate(t.Context(), encode(Ticket{Role: "user", Secret: "x"}), "", NewIdentity(), nil)
	reject(t, e)
	req := httptest.NewRequest("POST", "/v1", nil)
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
	req.Header.Set("X-Safe", encode(Request{Action: "nodes"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("bad client certificate accepted")
	}
	h.slots["full"] = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, e = h.upload(ctx, "test", Member{}, engine.Offer{Target: "full"}, false, w, uploadStream{ReadCloser: http.NoBody})
	reject(t, e)
	c.Runtime.State = t.TempDir() + "/" + strings.Repeat("x", 180)
	longPath, e := engine.Open(t.Context(), c, engine.Options{})
	must(t, e)
	defer longPath.Close()
	h.app = longPath
	reject(t, h.serve(ctx))
}

func TestExpiredAndRevokedAuthority(t *testing.T) {
	r, e := openRegistry(t.TempDir() + "/state")
	must(t, e)
	must(t, r.create("net"))
	i := invitation{Member: Member{Role: "node", Name: "web"}, Device: strings.Repeat("a", 64), Expires: time.Now().Add(time.Hour), Duration: time.Hour}
	must(t, r.invite("", "one", i))
	must(t, r.redeem("one", i.Device, "node", "web"))
	i.Device = strings.Repeat("b", 64)
	must(t, r.invite("", "two", i))
	reject(t, r.redeem("two", i.Device, "node", "web"))
	h := hub{registryFile: r}
	_, e = h.queue("absent", Request{Source: "web/system"})
	reject(t, e)
	r.data.Invites["unused"] = invitation{}
	r.data.Jobs["web/old"] = Job{}
	r.data.Jobs["web/current"] = Job{Expires: time.Now().Add(time.Hour)}
	must(t, r.revoke("", strings.Repeat("a", 64)))
	if len(r.data.Jobs) > 0 {
		t.Fatal("orphaned jobs")
	}
	i = invitation{Member: Member{Name: "ops", Role: "user", Allow: []string{"status", "members"}, On: "web/system"}, Expires: time.Now().Add(time.Hour), Duration: time.Hour}
	must(t, r.invite("", "ops", i))
	must(t, r.redeem("ops", "issuer", "user", "ops"))
	i.Duration = time.Minute
	must(t, r.invite("issuer", "a", i))
	must(t, r.invite("issuer", "b", i))
	user := r.data.Members["issuer"]
	user.Until = time.Now().Add(30 * time.Second)
	r.data.Members["issuer"] = user
	must(t, r.redeem("a", "alice", "user", "ops"))
	if r.data.Members["alice"].Until.After(user.Until) {
		t.Fatal("delegated access outlived issuer")
	}
	user.Until = time.Now().Add(-time.Minute)
	r.data.Members["issuer"] = user
	reject(t, r.redeem("b", "bob", "user", "ops"))
}

type fixture func(*http.Request) (*http.Response, error)

func (f fixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestIncompleteReplies(t *testing.T) {
	ctx := t.Context()
	var body, kind string
	c := Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: fixture(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			r.Body.Close()
		}
		return &http.Response{Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body)), StatusCode: 200}, nil
	})}}
	for _, body = range []string{"", "{}"} {
		_, e := c.Forward(ctx, engine.Offer{}, nil)
		reject(t, e)
		if body == "{}" && e != repo.ErrCorrupt {
			t.Fatal(e)
		}
	}
	kind = "application/x-tar"
	_, e := c.Do(ctx, Request{Action: "status"}, nil)
	reject(t, e)
	c.URL = "://invalid"
	_, e = c.Do(ctx, Request{}, nil)
	reject(t, e)
	_, e = c.Forward(ctx, engine.Offer{}, nil)
	reject(t, e)
	var invalid Identity
	if invalid.valid() {
		t.Fatal("empty identity accepted")
	}
	if decode("%%%", &invalid) == nil {
		t.Fatal("malformed invitation")
	}
	cfg := plan(t, "node: {name: web, network: demo, parent: vault}")
	a, e := engine.Open(ctx, cfg, engine.Options{})
	must(t, e)
	defer a.Close()
	h, e := openHub(a, nil)
	must(t, e)
	reject(t, h.step(ctx, &c))
	kind = "application/json"
	body = `{"ID":"unknown","Path":"other"}`
	c.URL = "http://local"
	must(t, h.step(ctx, &c))
	_, e = h.operate(ctx, "x", Member{Role: "user", On: "web/system", Allow: []string{"share"}}, Request{Action: "share", Source: "web/system"}, nil)
	reject(t, e)
	p := Profile{Network: "demo", Parent: "vault", URL: "https://127.0.0.1:1", Certificate: h.id.Certificate}
	must(t, secret.Atomic(filepath.Join(dir(cfg), "parent"), []byte(encode(p)), true))
	child, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	must(t, h.watch(child))
}
