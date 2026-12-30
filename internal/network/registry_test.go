package network

import (
	"context"
	"os"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func reject(t *testing.T, e error) {
	t.Helper()
	if e == nil {
		t.Fatal("unexpected success")
	}
}
func TestDevices(t *testing.T) {
	path := t.TempDir() + "/device"
	a, e := identityFile(path)
	must(t, e)
	b, e := identityFile(path)
	must(t, e)
	if a.ID() != b.ID() {
		t.Fatal("unstable device")
	}
	must(t, os.WriteFile(path, nil, 0600))
	_, e = identityFile(path)
	reject(t, e)
	p := Profile{Network: "net", Parent: "vault", URL: "http://localhost"}
	_, e = Connect(p, a)
	reject(t, e)
	p.URL = "https://localhost"
	_, e = Connect(p, a)
	reject(t, e)
	p.Certificate = b.Certificate
	_, e = Connect(p, a)
	must(t, e)
}
func TestRegistry(t *testing.T) {
	p := t.TempDir() + "/registry"
	r, e := openRegistry(p)
	must(t, e)
	must(t, r.create("demo"))
	reject(t, r.create("other"))
	i := invitation{Member: Member{Name: "bob", Role: "user", On: "web/system", Allow: []string{"members", "run"}}, Duration: time.Hour, Expires: time.Now().Add(time.Minute)}
	must(t, r.invite("", "token", i))
	reject(t, r.redeem("token", "one", "node", "bob"))
	must(t, r.redeem("token", "one", "user", "bob"))
	reject(t, r.redeem("token", "two", "user", "bob"))
	r, e = openRegistry(p)
	must(t, e)
	ctx, m, stop, e := r.start(t.Context(), "one")
	must(t, e)
	defer stop()
	if !m.can("run", "web/system") || m.can("read", "web/system") || m.can("run", "other/system") {
		t.Fatal("scope leak")
	}
	i.Duration = time.Minute
	i.Member.Allow = []string{"read"}
	reject(t, r.invite("one", "next", i))
	i.Member.Allow = []string{"run"}
	must(t, r.invite("one", "next", i))
	reject(t, r.redeem("next", "one", "user", "bob"))
	must(t, r.redeem("next", "two", "user", "bob"))
	reject(t, r.revoke("two", "one"))
	must(t, r.revoke("one", "two"))
	for _, role := range []string{"bad", "admin", "node"} {
		i.Member.Role = role
		reject(t, r.invite("one", "bad", i))
	}
	i.Member.Role = "user"
	for _, perm := range []string{"unknown", "prune"} {
		i.Member.Allow = []string{perm}
		reject(t, r.invite("", "bad", i))
	}
	i.Member.On = "*"
	reject(t, r.invite("", "bad", i))
	i.Member.On = "web/system"
	i.Member.Allow = []string{"run"}
	must(t, r.invite("one", "unused", i))
	must(t, r.revoke("", "one"))
	if ctx.Err() != context.Canceled {
		t.Fatal("request not revoked")
	}
	_, _, _, e = r.start(t.Context(), "one")
	reject(t, e)
	reject(t, r.redeem("unused", "three", "user", "bob"))
	i.Expires = time.Now().Add(-time.Minute)
	reject(t, r.invite("", "old", i))
	must(t, os.WriteFile(p, []byte("{}"), 0600))
	_, e = openRegistry(p)
	reject(t, e)
	r.path = p + "/dir"
	reject(t, r.update(func(d *registry) error { return nil }))
}
