package network

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/share"
	"github.com/xlsft/safe/internal/state"
)

func dir(c *config.Config) string { return filepath.Join(c.Runtime.State, "network") }
func Local(c *config.Config) *Client {
	return &Client{Profile: Profile{URL: "http://local"}, http: &http.Client{Transport: share.Dial(filepath.Join(dir(c), "control.sock")), Timeout: 30 * time.Second}}
}
func Activate(ctx context.Context, ticket, url string, id Identity, node *config.Node) (Profile, error) {
	var t Ticket
	if decode(ticket, &t) != nil || t.Secret == "" {
		return Profile{}, denied
	}
	if node != nil {
		if t.Role != "node" || node.Network != t.Network || node.Name != t.Name || node.Parent != "" && node.Parent != t.Parent {
			return Profile{}, denied
		}
	} else if t.Role == "node" {
		return Profile{}, denied
	}
	if url != "" {
		t.URL = url
	}
	c, e := Connect(t.Profile, id)
	if e != nil {
		return Profile{}, e
	}
	defer c.http.CloseIdleConnections()
	_, e = c.Do(ctx, Request{Action: "join", Token: t.Secret, Name: t.Name, Role: t.Role}, nil)
	return t.Profile, e
}

func parent(c *config.Config) (*Client, error) {
	b, e := secret.File(filepath.Join(dir(c), "parent"), true)
	var p Profile
	if e != nil || decode(string(b), &p) != nil || p.Network != c.Node.Network || c.Node.Parent != "" && p.Parent != c.Node.Parent {
		return nil, errors.New("parent unavailable, join the network first")
	}
	b, e = secret.File(filepath.Join(dir(c), "identity"), true)
	var id Identity
	if e != nil || decode(string(b), &id) != nil {
		return nil, denied
	}
	return Connect(p, id)
}

func Sender(c *config.Config) engine.Forward {
	return func(ctx context.Context, q engine.Offer, capture engine.Capture) (repo.Snapshot, error) {
		// A join can replace the profile during a poll. Use the client
		// that polled the command for both capture and receipt lookup.
		if client, ok := ctx.Value(pollClientKey{}).(*Client); ok {
			return client.Forward(ctx, q, capture)
		}
		client, e := parent(c)
		if e != nil {
			return repo.Snapshot{}, errors.Join(engine.ErrParentOffline, e)
		}
		defer client.http.CloseIdleConnections()
		return client.Forward(ctx, q, capture)
	}
}

func (h *hub) local(ctx context.Context, q Request) (Reply, error) {
	c := h.app.Config()
	if q.Action == "identity" {
		return Reply{Device: h.id.ID(), Network: h.profile().Network}, nil
	}
	if q.Action == "join" {
		p, e := Activate(ctx, q.Token, q.Path, h.id, c.Node)
		if e != nil {
			return Reply{}, e
		}
		return Reply{Network: p.Network, Device: h.id.ID()}, secret.Atomic(filepath.Join(dir(c), "parent"), []byte(encode(p)), false)
	}
	if c.Node.Listen == "" {
		return Reply{}, denied
	}
	return h.membership("", q)
}

type commandKey struct{}
type pollClientKey struct{}

// The watcher handles one command at a time. An empty result records
// admission before the first hook. After a restart it permits only a
// receipt lookup. A terminal record permits only an acknowledgement.
type command struct {
	Source, ID, Result string
	Origin             string        `json:",omitempty"`
	Offer              *engine.Offer `json:",omitempty"`
}

// Keep the active command at the top level for pre-upgrade journals.
// Pending admissions may be probed but must never start another capture.
type commandJournal struct {
	command
	Pending []command `json:",omitempty"`
}

func (h *hub) resume(ctx context.Context, cfg *config.Config, journal *commandJournal, origin string) ([]string, error) {
	if journal.Result != "" && (journal.Origin == "" || journal.Origin == origin) {
		return nil, nil
	}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var skip []string
	// Rotate the first lookup so one timeout cannot exhaust every
	// iteration's budget before another source gets a chance.
	jobs := append([]command{journal.command}, journal.Pending...)
	start := h.nextProbe % len(jobs)
	h.nextProbe = (start + 1) % len(jobs)
	for offset := range jobs {
		i := (start + offset) % len(jobs)
		job := jobs[i]
		var err error
		switch {
		case job.Origin != "" && job.Origin != origin:
			// Preserve other registries' records without disclosing their IDs.
			continue
		case job.Result != "":
			// Only resend the saved acknowledgement.
		case bounded.Err() != nil:
			err = engine.ErrUnconfirmed
		case job.Offer != nil:
			err = engine.ResolveCommand(bounded, h.app, *job.Offer)
		case cfg.Sources[job.Source].Parent != "":
			// A legacy admission has no saved offer.
			_, err = h.app.ResolveOccurrence(bounded, job.Source, job.ID)
			if errors.Is(err, engine.ErrParentOffline) {
				return nil, err
			}
		default:
			err = engine.ErrUnconfirmed
		}
		if !errors.Is(err, engine.ErrUnconfirmed) {
			if i != 0 {
				journal.Pending[i-1], journal.command = journal.command, job
			}
			return nil, err
		}
		skip = append(skip, job.ID)
	}
	return skip, engine.ErrUnconfirmed
}

func (h *hub) step(ctx context.Context, c *Client) error {
	cfg := h.app.Config()
	path := filepath.Join(dir(cfg), "command.json")
	// Bind each command to both peers, independent of address changes.
	origin := c.Network + ":" + c.Parent + ":" + cfg.Node.Name + ":" + c.peerIDs
	ctx = context.WithValue(ctx, pollClientKey{}, c)
	ctx, publish := engine.DeferCommandResult(ctx)
	var job commandJournal
	save := func() error {
		data, _ := json.Marshal(job)
		return state.Write(cfg, path, data, false)
	}
	data, e := secret.File(path, true)
	var skip []string
	if e == nil {
		if json.Unmarshal(data, &job) != nil {
			return errors.New("invalid network command journal")
		}
		for _, j := range append([]command{job.command}, job.Pending...) {
			if j.ID == "" || j.Source == "" || j.Offer != nil && (j.Offer.Run != j.ID || j.Offer.Source != j.Source) {
				return errors.New("invalid network command journal")
			}
		}
		skip, e = h.resume(ctx, cfg, &job, origin)
		if errors.Is(e, engine.ErrParentOffline) {
			return e
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if job.ID == "" || errors.Is(e, engine.ErrUnconfirmed) {
		started := time.Now()
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		reply, err := c.Do(bounded, Request{Action: "poll", Skip: skip}, nil)
		cancel()
		if err != nil {
			return err
		}
		if reply.ID == "" && len(skip) == 0 {
			return nil
		}
		if reply.ID == "" || reply.ID == job.ID || slices.ContainsFunc(job.Pending, func(j command) bool { return j.ID == reply.ID }) {
			// Older receivers may redeliver a command despite the skip list.
			return engine.ErrUnconfirmed
		}
		if job.ID != "" {
			job.Pending = append(job.Pending, job.command)
		}
		job.command = command{Source: reply.Path, ID: reply.ID, Origin: origin}
		// Count transport and worker waits against the lease without clock sync.
		run := context.WithValue(ctx, commandKey{}, func(q engine.Offer) error {
			job.Offer = &q
			return save()
		})
		if reply.Lease > 0 {
			var stop context.CancelFunc
			run, stop = context.WithDeadline(run, started.Add(reply.Lease))
			defer stop()
		}
		e = engine.RunCommand(run, h.app, job.Source, job.ID)
		if run.Err() != nil || errors.Is(e, state.ErrBusy) || errors.Is(e, engine.ErrUnconfirmed) {
			return nil
		}
		if errors.Is(e, engine.ErrParentOffline) {
			return e
		}
	}
	if job.Result == "" {
		job.Result = "failed"
		if errors.Is(e, engine.ErrHeld) {
			job.Result = "held"
		} else if e == nil {
			job.Result = "completed"
		}
	}
	if e = save(); e != nil {
		return e
	}
	publish()
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, e = c.Do(bounded, Request{Action: "poll", Source: job.Source, Selector: job.ID, Result: job.Result}, nil)
	if e != nil {
		return e
	}
	if len(job.Pending) > 0 {
		job.command, job.Pending = job.Pending[0], job.Pending[1:]
		return save()
	}
	return os.Remove(path)
}

func (h *hub) watch(ctx context.Context) error {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var client *Client
	for {
		if client == nil {
			client, _ = parent(h.app.Config())
		}
		if client != nil {
			if e := h.step(ctx, client); e != nil {
				client.http.CloseIdleConnections()
				client = nil
				if ctx.Err() == nil {
					slog.Warn("network poll or remote run failed")
				}
			}
		}
		select {
		case <-ctx.Done():
			if client != nil {
				client.http.CloseIdleConnections()
			}
			return nil
		case <-ticker.C:
		}
	}
}
func openHub(a *engine.App, s *share.Service) (*hub, error) {
	c := a.Config()
	id, e := identityFile(filepath.Join(dir(c), "identity"))
	if e != nil {
		return nil, e
	}
	r, e := openRegistry(filepath.Join(dir(c), "registry.json"))
	if e != nil {
		return nil, e
	}
	h := &hub{registryFile: r, app: a, shares: s, id: id, seen: map[string]time.Time{}, slots: map[string]chan struct{}{}}
	for k, v := range c.Receive {
		h.slots[k] = make(chan struct{}, v.Concurrency)
	}
	return h, nil
}

func (h *hub) serve(ctx context.Context) error {
	c := h.app.Config()
	path := filepath.Join(dir(c), "control.sock")
	if st, e := os.Lstat(path); e == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return errors.New("control socket path occupied")
		}
		if e = os.Remove(path); e != nil {
			return e
		}
	}
	l, e := net.Listen("unix", path)
	if e != nil {
		return e
	}
	defer l.Close()
	base := func(net.Listener) context.Context { return ctx }
	control := &http.Server{Handler: h, BaseContext: base, ReadHeaderTimeout: 5 * time.Second}
	defer control.Close()
	done := make(chan error, 2)
	go func() { done <- control.Serve(l) }()
	if address := c.Node.Listen; address != "" {
		remote, e := net.Listen("tcp", address)
		if e != nil {
			return e
		}
		defer remote.Close()
		// TLS proves possession of the private key. The registry authorizes
		// the exact public key per request, including on reused connections.
		cfg := &tls.Config{Certificates: []tls.Certificate{h.id.pair()}, MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAnyClientCert}
		srv := &http.Server{Handler: h, BaseContext: base, TLSConfig: cfg, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10}
		defer srv.Close()
		go func() { done <- srv.ServeTLS(remote, "", "") }()
	}
	select {
	case <-ctx.Done():
		return nil
	case e := <-done:
		return e
	}
}

// Serve ties the worker, network and optional download gateway to one lifetime.
func Serve(ctx context.Context, a *engine.App) error {
	c := a.Config()
	s := share.New(a)
	var jobs []func(context.Context) error
	if c.Share != nil {
		jobs = append(jobs, s.Serve)
	}
	if c.Node != nil {
		unlock, e := state.Lock(c.Runtime.State, "network", true)
		if e != nil {
			return e
		}
		defer unlock()
		h, e := openHub(a, s)
		if e != nil {
			return e
		}
		jobs = append(jobs, h.serve)
		if c.Node.Network != "" {
			jobs = append(jobs, h.watch)
		}
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	// A listener failure cancels the worker. Finish startup cleanup before
	// any listener can fail or accept requests for this coordinator.
	ready := make(chan struct{})
	done := make(chan error, len(jobs)+1)
	go func() { done <- engine.ServeWithReady(child, a, ready) }()
	select {
	case err := <-done:
		return err
	case <-ready:
	}
	for _, job := range jobs {
		go func() { done <- job(child) }()
	}
	first := <-done
	cancel()
	for range jobs {
		first = errors.Join(first, <-done)
	}
	return first
}
