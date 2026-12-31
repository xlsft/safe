package network

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
	"github.com/xlsft/safe/internal/transport/s3client"
)

func plan(t *testing.T, text string) *config.Config {
	t.Helper()
	d, e := os.MkdirTemp("/tmp", "safe-net-")
	must(t, e)
	t.Cleanup(func() { os.RemoveAll(d) })
	must(t, os.WriteFile(d+"/safe.yaml", []byte("runtime: {state: "+d+"/state, cache: "+d+"/cache}\n"+text), 0600))
	c, e := config.Load(d + "/safe.yaml")
	must(t, e)
	return c
}
func start(t *testing.T, a *engine.App) *Client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, a) }()
	t.Cleanup(func() { cancel(); must(t, <-done); a.Close() })
	l := Local(a.Config())
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := l.Do(ctx, Request{Action: "identity"}, nil); e == nil {
			return l
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("operator socket missing")
	return nil
}
func call(t *testing.T, c *Client, q Request) Reply {
	t.Helper()
	out, e := c.Do(t.Context(), q, nil)
	must(t, e)
	return out
}
func fail(t *testing.T, c *Client, q Request) {
	t.Helper()
	_, e := c.Do(t.Context(), q, nil)
	reject(t, e)
}
func networkStore(t *testing.T) (string, string) {
	t.Helper()
	endpoint := os.Getenv("SAFE_TEST_S3")
	if endpoint == "" {
		t.Skip("requires loopback S3")
	}
	u, e := url.Parse(endpoint)
	must(t, e)
	if u.Hostname() != "127.0.0.1" || u.Scheme != "http" {
		t.Fatal("loopback S3 required")
	}
	ctx := t.Context()
	d := t.TempDir()
	for k, v := range map[string]string{"AWS_CONFIG_FILE": d + "/aws", "AWS_SHARED_CREDENTIALS_FILE": d + "/none", "AWS_EC2_METADATA_DISABLED": "true", "AWS_ENDPOINT_URL_S3": endpoint, "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_REGION": "us-east-1"} {
		t.Setenv(k, v)
	}
	must(t, os.WriteFile(d+"/aws", []byte("[default]\nregion=us-east-1\naws_access_key_id=test\naws_secret_access_key=test\nendpoint_url="+endpoint+"\n"), 0600))
	st, e := s3client.New(ctx, config.S3{Profile: "default"}, nil)
	must(t, e)
	b := "network-" + repo.Nonce()
	_, e = st.API.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &b})
	must(t, e)
	key, e := age.GenerateX25519Identity()
	must(t, e)
	must(t, os.WriteFile(d+"/key", []byte(key.String()), 0600))
	return b, d
}

func TestNetworkRoundTrip(t *testing.T) {
	ctx := t.Context()
	b, d := networkStore(t)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	addr := l.Addr().String()
	l.Close()
	c := plan(t, fmt.Sprintf(`node: {name: vault, listen: "%s"}
stores:
  archive:
    s3: {profile: default, bucket: %s}
    repository: {identity: {file: %s/key}, block: 1MiB}
receive:
  backup: {to: archive, allow: [web/system, web/files, other/system], restore: %s}
share: {url: https://download.example.org, ttl: 1h, sources: [web/system]}
`, addr, b, d, d))
	vault, e := engine.Open(ctx, c, engine.Options{})
	must(t, e)
	must(t, vault.Init(ctx, "archive"))
	local := start(t, vault)
	reject(t, Serve(ctx, vault))
	boot := call(t, local, Request{Action: "create", Name: "demo"})
	fail(t, local, Request{Action: "create", Name: "other"})
	adminID := NewIdentity()
	profile, e := Activate(ctx, boot.Token, "https://"+addr, adminID, nil)
	must(t, e)
	_, e = Activate(ctx, boot.Token, "", NewIdentity(), nil)
	reject(t, e)
	admin, e := Connect(profile, adminID)
	must(t, e)
	guest, e := Connect(profile, NewIdentity())
	must(t, e)
	fail(t, guest, Request{Action: "status"})
	fail(t, admin, Request{Action: "create"})
	fail(t, admin, Request{Action: "invite", Name: "vault", Role: "node", TTL: time.Hour})
	data := bytes.Repeat([]byte("hello"), 300000)
	must(t, os.Mkdir(d+"/input", 0700))
	must(t, os.WriteFile(d+"/input/data", data, 0600))
	child := plan(t, fmt.Sprintf(`node: {name: web, network: demo, parent: vault}
sources:
  system:
    server: {local: true, root: %s/input}
    to: {parent: backup}
    guard: {min_size: 10B}
    schedule: {cron: "0 2 * * *"}
    tags: 3
`, d))
	sender, e := engine.Open(ctx, child, engine.Options{Forward: Sender(child)})
	must(t, e)
	_, e = sender.Run(ctx, "system")
	reject(t, e)
	operator := start(t, sender)
	device := call(t, operator, Request{Action: "identity"}).Device
	fail(t, operator, Request{Action: "create", Name: "test"})
	ticket := call(t, admin, Request{Action: "invite", Name: "web", Role: "node", Device: device, TTL: time.Hour, Access: 24 * time.Hour}).Token
	_, e = Activate(ctx, ticket, "", NewIdentity(), nil)
	reject(t, e)
	_, e = Activate(ctx, ticket, "", NewIdentity(), child.Node)
	reject(t, e)
	call(t, operator, Request{Action: "join", Token: ticket})
	if len(call(t, admin, Request{Action: "nodes"}).Members) != 1 {
		t.Fatal("missing node")
	}
	source := "web/system"
	first, e := sender.Run(ctx, "system")
	must(t, e)
	replay, e := sender.RunOccurrence(ctx, "system", first.Run)
	must(t, e)
	if replay.ID != first.ID {
		t.Fatal("replay changed ID")
	}
	call(t, admin, Request{Action: "prune", Source: "backup"})
	out := call(t, admin, Request{Action: "restore", Source: source, Selector: "latest"})
	restored, e := os.ReadFile(out.Path + "/data")
	must(t, e)
	if !bytes.Equal(data, restored) {
		t.Fatal("restore differs")
	}
	var download bytes.Buffer
	_, e = admin.Do(ctx, Request{Action: "read", Source: source, Selector: "latest", All: true}, &download)
	must(t, e)
	tr := tar.NewReader(&download)
	_, e = tr.Next()
	must(t, e)
	payload, e := io.ReadAll(tr)
	must(t, e)
	if !bytes.Equal(payload, data) {
		t.Fatal("download differs")
	}
	invite := call(t, admin, Request{Action: "invite", Name: "ops", Role: "user", Source: source, Allow: []string{"status", "snapshots", "run"}, TTL: time.Hour, Access: time.Hour})
	id := NewIdentity()
	p, e := Activate(ctx, invite.Token, "", id, nil)
	must(t, e)
	user, e := Connect(p, id)
	must(t, e)
	for _, cmd := range []string{"share", "restore", "read", "unknown", "approve", "reject", "prune", "revoke", "poll"} {
		fail(t, user, Request{Action: cmd, Source: source, Selector: "latest"})
	}
	fail(t, user, Request{Action: "snapshots", Source: "other/system"})
	if rows := call(t, user, Request{Action: "snapshots", Source: source}).Snapshots; len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatal(rows)
	}
	if rows := call(t, user, Request{Action: "status"}).Status; len(rows) != 1 || rows[0].Latest != first.ID {
		t.Fatal(rows)
	}
	call(t, admin, Request{Action: "members"})
	readerInvite := call(t, admin, Request{Action: "invite", Name: "reader", Role: "user", Source: source, Allow: []string{"share", "read"}, TTL: time.Hour, Access: time.Hour})
	readerID := NewIdentity()
	_, e = Activate(ctx, readerInvite.Token, "", readerID, nil)
	must(t, e)
	reader, e := Connect(profile, readerID)
	must(t, e)
	link := call(t, reader, Request{Action: "share", Source: source, Selector: "latest", All: true, TTL: time.Minute})
	if link.Share == nil || link.Share.Grant.Snapshot != first.ID {
		t.Fatal("wrong pinned grant")
	}

	if len(call(t, reader, Request{Action: "shares"}).Grants) != 1 || len(call(t, user, Request{Action: "shares"}).Grants) != 0 {
		t.Fatal("leaked private grants")
	}
	fail(t, user, Request{Action: "unshare", Device: link.Share.Grant.ID})
	call(t, reader, Request{Action: "unshare", Device: link.Share.Grant.ID})
	call(t, reader, Request{Action: "share", Source: source, Selector: "latest", All: true, TTL: time.Minute})
	fail(t, admin, Request{Action: "prune", Source: "backup"})
	call(t, admin, Request{Action: "revoke", Device: readerID.ID()})
	call(t, admin, Request{Action: "prune", Source: "backup"})
	fail(t, admin, Request{Action: "prune", Source: "absent"})
	fail(t, admin, Request{Action: "read", Source: source, Selector: "latest"})
	fail(t, admin, Request{Action: "read", Source: source, Selector: "nope", All: true})
	fail(t, admin, Request{Action: "share", Source: source, TTL: -1})
	request := Request{Action: "run", Source: source}
	job := call(t, user, request)
	if call(t, user, request).ID != job.ID {
		t.Fatal("duplicate job")
	}
	until := time.Now().Add(12 * time.Second)
	for {
		if time.Now().After(until) {
			t.Fatal("job was not acknowledged")
		}
		info := call(t, user, Request{Action: "status"}).Status[0]
		if info.Result == "completed" && info.LastCommand == job.ID && info.Pending == "" && info.Latest != first.ID && !info.LastSeen.IsZero() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	must(t, os.WriteFile(d+"/input/data", []byte("x"), 0600))
	held, e := sender.Run(ctx, "system")
	if !errors.Is(e, engine.ErrHeld) {
		t.Fatal(e)
	}
	holds := call(t, user, Request{Action: "holds", Source: source})
	if len(holds.Snapshots) != 1 {
		t.Fatal("expected hold")
	}
	if held != holds.Snapshots[0] || held.ID == "" || held.LogicalSize() != 1 || held.Reason != "min_size" {
		t.Fatalf("sender and receiver disagree on hold: %+v vs %+v", held, holds.Snapshots[0])
	}
	replay, e = sender.RunOccurrence(ctx, "system", held.Run)
	if !errors.Is(e, engine.ErrHeld) || replay != held {
		t.Fatalf("held replay: %+v err=%v", replay, e)
	}
	call(t, admin, Request{Action: "reject", Source: source, Selector: holds.Snapshots[0].ID})
	remote, e := parent(child)
	must(t, e)
	fail(t, remote, Request{Action: "nodes"})
	q := engine.Offer{Target: "backup", Source: "files", Run: repo.Nonce(), Selection: repo.Nonce(), Kind: "s3", Prefix: "a/"}
	_, e = remote.Forward(ctx, q, func(add server.Sink) error {
		return add(repo.Entry{Path: []byte("a/../opaque"), Kind: "object", Size: 2}, strings.NewReader("ok"))
	})
	must(t, e)
	q.Run = repo.Nonce()
	_, e = remote.Forward(ctx, q, func(add server.Sink) error { return add(repo.Entry{Path: []byte("b/file"), Kind: "object"}, nil) })
	reject(t, e)
	q.Run = repo.Nonce()
	_, e = remote.Forward(ctx, q, func(server.Sink) error { return io.ErrUnexpectedEOF })
	reject(t, e)
	if rows := call(t, admin, Request{Action: "snapshots", Source: "web/files"}).Snapshots; len(rows) != 1 {
		t.Fatal("partial upload published")
	}
	q.Target = "missing"
	_, e = remote.Forward(ctx, q, nil)
	reject(t, e)
	t.Run("publication survives missing acknowledgement", func(t *testing.T) {
		peer := NewIdentity()
		ticket := call(t, admin, Request{Action: "invite", Role: "node", Name: "other", Device: peer.ID(), TTL: time.Minute, Access: time.Hour})
		p, err := Activate(ctx, ticket.Token, "", peer, &config.Node{Name: "other", Network: "demo"})
		must(t, err)
		client, err := Connect(p, peer)
		must(t, err)
		defer client.http.CloseIdleConnections()
		source := "other/system"
		offer := engine.Offer{Target: "backup", Source: "system", Selection: repo.Nonce(), Kind: "s3", Guard: config.Guard{MinSize: "2B"}}
		for _, want := range []string{"completed", "held"} {
			payload := "data"
			if want == "held" {
				payload = "x"
			}
			job := call(t, admin, Request{Action: "run", Source: source})
			offer.Run = call(t, client, Request{Action: "poll"}).ID
			if offer.Run != job.ID {
				t.Fatal("wrong delivery")
			}
			_, err = client.Forward(ctx, offer, func(add server.Sink) error {
				return add(repo.Entry{Path: []byte("object"), Kind: "object", Size: int64(len(payload))}, strings.NewReader(payload))
			})
			if want == "completed" {
				must(t, err)
			} else if !errors.Is(err, engine.ErrHeld) {
				t.Fatal(err)
			}
			// No acknowledgement from the sender. A fresh poll must be empty.
			if call(t, client, Request{Action: "poll"}).ID != "" {
				t.Fatal("redelivered published command")
			}
			info := call(t, admin, Request{Action: "status", Source: source}).Status[0]
			if info.LastCommand != offer.Run || info.Result != want {
				t.Fatal(info)
			}
		}
	})
	call(t, admin, Request{Action: "revoke", Device: id.ID()})
	fail(t, user, Request{Action: "status"})
	call(t, admin, Request{Action: "revoke", Device: device})
	fail(t, remote, Request{Action: "poll"})
}

func TestInvalidProtocol(t *testing.T) {
	h := new(hub)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	_, e := Activate(t.Context(), "bad", "", NewIdentity(), nil)
	reject(t, e)
}

func TestJoinDoesNotCreateRoutes(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	addr := l.Addr().String()
	l.Close()
	vault := plan(t, "node: {name: vault, listen: '"+addr+"'}")
	member := plan(t, "node: {name: private, network: lab}")
	a, e := engine.Open(t.Context(), vault, engine.Options{})
	must(t, e)
	parent := start(t, a)
	call(t, parent, Request{Action: "create", Name: "lab"})
	b, e := engine.Open(t.Context(), member, engine.Options{})
	must(t, e)
	local := start(t, b)
	id := call(t, local, Request{Action: "identity"}).Device
	ticket := call(t, parent, Request{Action: "invite", Name: "private", Role: "node", Device: id, TTL: time.Minute, Access: time.Hour})
	call(t, local, Request{Action: "join", Token: ticket.Token})
	if nodes := call(t, parent, Request{Action: "nodes"}).Members; len(nodes) != 1 || nodes[id].Name != "private" || member.Node.Parent != "" || len(member.Stores) != 0 {
		t.Fatal("membership changed plan")
	}
}

// Exercise simultaneous enrollment and registry restart without running jobs
// or provisioning a store. Each client proves a different private key.
func TestFleetReconnect(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	addr := l.Addr().String()
	l.Close()
	cfg := plan(t, "node: {name: vault, listen: '"+addr+"'}")
	const count = 32
	clients := make(chan *Client, count)
	t.Run("enroll", func(t *testing.T) {
		ctx := t.Context()
		a, e := engine.Open(ctx, cfg, engine.Options{})
		must(t, e)
		local := start(t, a)
		boot := call(t, local, Request{Action: "create", Name: "fleet"})
		id := NewIdentity()
		p, e := Activate(ctx, boot.Token, "", id, nil)
		must(t, e)
		admin, e := Connect(p, id)
		must(t, e)
		var wg sync.WaitGroup
		for n := range count {
			wg.Go(func() {
				device := NewIdentity()
				name := fmt.Sprintf("worker_%02d", n)
				invite, e := admin.Do(ctx, Request{Action: "invite", Role: "node", Name: name, Device: device.ID(), Access: time.Hour, TTL: time.Minute}, nil)
				if e != nil {
					t.Error(e)
					return
				}
				info, e := Activate(ctx, invite.Token, "", device, &config.Node{Name: name, Network: "fleet"})
				if e != nil {
					t.Error(e)
					return
				}
				client, e := Connect(info, device)
				if e != nil {
					t.Error(e)
					return
				}
				if _, e = client.Do(ctx, Request{Action: "poll"}, nil); e != nil {
					t.Error(e)
				}
				clients <- client
			})
		}
		wg.Wait()
		if len(call(t, admin, Request{Action: "nodes"}).Members) != count {
			t.Fatal("lost members")
		}
	})
	close(clients)
	a, e := engine.Open(t.Context(), cfg, engine.Options{})
	must(t, e)
	local := start(t, a)
	if len(call(t, local, Request{Action: "nodes"}).Members) != count {
		t.Fatal("registry lost after restart")
	}
	for client := range clients {
		client.http.CloseIdleConnections()
		call(t, client, Request{Action: "poll"})
		client.http.CloseIdleConnections()
	}
}
