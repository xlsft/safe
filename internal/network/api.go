package network

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/share"
	"github.com/xlsft/safe/internal/state"
)

type Request struct {
	Skip                                                      []string `json:",omitempty"`
	Result                                                    string
	Action, Name, Device, Source, Selector, Token, Role, Path string
	Allow                                                     []string
	TTL, Access                                               time.Duration
	All, Apply                                                bool
	Offer                                                     *engine.Offer
}
type Status struct {
	LastCommand, Result string
	Source              string
	LastSeen            time.Time
	Latest              string
	Completed           time.Time
	Pending             string
}
type Reply struct {
	Omitted                *engine.Omissions `json:",omitempty"`
	Lease                  time.Duration     `json:",omitempty"`
	Grants                 []share.Info      `json:",omitempty"`
	Error, Token, ID, Path string            `json:",omitempty"`
	Ready                  bool              `json:",omitempty"`
	Device, Network        string            `json:",omitempty"`
	Members                map[string]Member `json:",omitempty"`
	Status                 []Status          `json:",omitempty"`
	Snapshots              []repo.Snapshot   `json:",omitempty"`
	Snapshot               *repo.Snapshot    `json:",omitempty"`
	Share                  *share.Issued     `json:",omitempty"`
}
type hub struct {
	*registryFile
	app    *engine.App
	shares *share.Service
	id     Identity
	slots  map[string]chan struct{}
	seen   map[string]time.Time

	nextProbe int // Owned by the single command watcher.
}

func (h *hub) profile() Profile {
	h.Lock()
	defer h.Unlock()
	n := h.app.Config().Node
	return Profile{h.data.Network, n.Name, "https://" + n.Listen, h.id.Certificate}
}
func (h *hub) membership(id string, q Request) (Reply, error) {
	var out Reply
	switch q.Action {
	case "create":
		if id != "" {
			return out, denied
		}
		if e := h.create(q.Name); e != nil {
			return out, e
		}
		q.Role = "admin"
		q.Name = "admin"
		q.TTL = 15 * time.Minute
		q.Access = 365 * 24 * time.Hour
		fallthrough
	case "invite":
		token := rand.Text() + rand.Text()
		if q.TTL <= 0 || q.TTL > 24*time.Hour || q.Access > 10*365*24*time.Hour || q.Role == "node" && q.Name == h.app.Config().Node.Name {
			return out, denied
		}
		i := invitation{Member: Member{Name: q.Name, On: q.Source, Role: q.Role, Allow: q.Allow}, Device: q.Device, Expires: time.Now().Add(q.TTL), Duration: q.Access}
		if e := h.invite(id, token, i); e != nil {
			return out, e
		}
		out.Token = encode(Ticket{h.profile(), q.Role, q.Name, token})
	case "revoke":
		if e := h.revoke(id, q.Device); e != nil {
			return out, e
		}
		h.shares.RevokeOwner(q.Device)
	case "nodes", "members":
		h.Lock()
		defer h.Unlock()
		actor := h.data.actor(id)
		out.Members = map[string]Member{}
		for key, m := range h.data.Members {
			if q.Action == "members" && actor.delegates(m) || q.Action == "nodes" && m.Role == "node" && (actor.Role == "admin" || actor.can("status", actor.On) && strings.HasPrefix(actor.On, m.Name+"/")) {
				out.Members[key] = m
			}
		}
	default:
		return out, denied
	}
	return out, nil
}

// The first terminal result wins. A delayed acknowledgement must never
// overwrite a published result or a newer command for this source.
func (h *hub) finishLocked(key, id, result string) error {
	j, ok := h.data.Jobs[key]
	if !ok || j.ID != id || j.Result != "" && (j.Result != "expired" || j.RunUntil.IsZero()) {
		return nil
	}
	if !slices.Contains([]string{"failed", "held", "completed"}, result) {
		return denied
	}
	return h.updateLocked(func(d *registry) error {
		j.Result = result
		d.Jobs[key] = j
		return nil
	})
}

func (h *hub) poll(m Member, q Request) (Reply, error) {
	h.Lock()
	defer h.Unlock()
	h.seen[m.Name] = time.Now().UTC()
	if q.Selector != "" {
		return Reply{}, h.finishLocked(m.Name+"/"+q.Source, q.Selector, q.Result)
	}
	// Persist delivery before replying. A redelivery after restart renews
	// the same occurrence. Idle polls need no registry write.
	for source := range h.data.Jobs {
		if !strings.HasPrefix(source, m.Name+"/") || h.data.job(source).Result != "" || slices.Contains(q.Skip, h.data.Jobs[source].ID) {
			continue
		}
		var out Reply
		err := h.updateLocked(func(d *registry) error {
			j := d.Jobs[source]
			if j.Result == "" {
				timeout, _ := time.ParseDuration(h.app.Config().Limits.Timeout)
				window := timeout + 15*time.Minute
				j.RunUntil = time.Now().Add(window)
				d.Jobs[source] = j
				out = Reply{ID: j.ID, Lease: window, Path: strings.TrimPrefix(source, m.Name+"/")}
			}
			return nil
		})
		if err != nil {
			return Reply{}, err
		}
		return out, nil
	}
	return Reply{}, nil
}
func (h *hub) queue(id string, q Request) (Reply, error) {
	job := Job{ID: repo.Nonce(), Issuer: id, Expires: time.Now().Add(15 * time.Minute)}
	e := h.update(func(d *registry) error {
		if !d.actor(id).can("run", q.Source) {
			return denied
		}
		if old := d.job(q.Source); old.ID != "" && old.Result == "" {
			job = old
		} else {
			d.Jobs[q.Source] = job
		}
		return nil
	})
	return Reply{ID: job.ID}, e
}

func (h *hub) operate(ctx context.Context, id string, m Member, q Request, w http.ResponseWriter) (Reply, error) {
	var out Reply
	if m.Role == "node" {
		if q.Action == "poll" {
			return h.poll(m, q)
		}
		return out, denied
	}
	switch q.Action {
	case "nodes", "members", "invite", "revoke":
		return h.membership(id, q)
	case "shares", "unshare":
		if q.Action == "unshare" && q.Device == "" {
			return out, denied
		}
		key := ""
		if q.Action == "unshare" {
			key = q.Device
		}
		grants, e := h.shares.Grants(id, m.Role == "admin", key)
		return Reply{Grants: grants}, e
	case "status":
		for _, receiver := range h.app.Config().Receive {
			for _, src := range receiver.Allow {
				if !m.can("status", src) || q.Source != "" && q.Source != src {
					continue
				}
				node, _, _ := strings.Cut(src, "/")
				h.Lock()
				info := Status{Source: src, LastSeen: h.seen[node]}
				job := h.data.job(src)
				if job.Result != "" {
					info.LastCommand, info.Result = job.ID, job.Result
				} else {
					info.Pending = job.ID
				}
				h.Unlock()
				_, v, e := h.app.Lookup(ctx, "", strings.Replace(src, "/", ".", 1)+"@latest")
				if e == nil {
					info.Latest = v.ID
					info.Completed = v.Completed
				} else if !errors.Is(e, repo.ErrMissing) {
					return out, e
				}
				out.Status = append(out.Status, info)
			}
		}
		return out, nil
	case "prune":
		if !m.can("prune", q.Source) {
			return out, denied
		}
		v, ok := h.app.Config().Receive[q.Source]
		if !ok {
			return out, denied
		}
		rows, e := h.app.Prune(ctx, v.To, v.Maintenance, q.Apply)
		return Reply{Snapshots: rows}, e
	}
	for _, v := range h.app.Config().Receive {
		if !slices.Contains(v.Allow, q.Source) {
			continue
		}
		source := strings.Replace(q.Source, "/", ".", 1)
		ref := source + "@" + q.Selector
		perm := q.Action
		switch q.Action {
		case "approve", "reject":
			perm = "review"
		case "holds":
			perm = "snapshots"
		}
		if !m.can(perm, q.Source) {
			return out, denied
		}
		switch q.Action {
		case "run":
			return h.queue(id, q)
		case "snapshots", "holds":
			rows, e := h.app.Snapshots(ctx, v.To, q.Action == "holds")
			for _, s := range rows {
				if s.Source == source {
					out.Snapshots = append(out.Snapshots, s)
				}
			}
			return out, e
		case "approve", "reject":
			return out, h.app.Review(ctx, source, q.Selector, q.Action == "approve")
		case "share":
			if !m.can("read", q.Source) || q.TTL < 0 {
				return out, denied
			}
			req := share.Request{Ref: ref, All: q.All, Path: q.Path}
			if q.TTL != 0 {
				req.TTL = q.TTL.String()
			}
			link, e := h.shares.Issue(ctx, req, id, m.Until)
			return Reply{Share: &link}, e
		case "restore":
			if v.Restore == "" || !m.can("read", q.Source) {
				return out, denied
			}
			dest := filepath.Join(v.Restore, source+"-"+repo.Nonce())
			return Reply{Path: dest}, h.app.Restore(ctx, v.To, ref, dest)
		case "read":
			if q.All == (q.Path != "") {
				return out, denied
			}
			x, e := h.app.Export(ctx, ref, q.Path)
			if e != nil {
				return out, e
			}
			defer x.Close()
			// A stalled client can block Write even after membership is revoked.
			// Finish the callback before net/http reuses the response writer.
			done := make(chan struct{})
			stop := context.AfterFunc(ctx, func() {
				defer close(done)
				http.NewResponseController(w).SetWriteDeadline(time.Now())
			})
			defer func() {
				if !stop() {
					<-done
				}
			}()
			if x.Omitted != (engine.Omissions{}) {
				w.Header().Set("X-Safe-Omitted", encode(x.Omitted))
			}
			w.Header().Set("Content-Length", fmt.Sprint(x.Size))
			w.Header().Set("Content-Type", "application/x-tar")
			w.WriteHeader(200)
			if e = x.WriteRange(ctx, w, 0, x.Size); e != nil {
				panic(http.ErrAbortHandler)
			}
			return out, nil
		}
	}
	return out, denied
}

func respond(w http.ResponseWriter, out Reply, e error) {
	if e != nil {
		snapshot := out.Snapshot
		out = Reply{Error: "operation failed"}
		if errors.Is(e, denied) {
			out.Error = denied.Error()
			w.WriteHeader(http.StatusForbidden)
		} else if errors.Is(e, state.ErrBusy) {
			out.Error = "busy"
		} else if errors.Is(e, engine.ErrHeld) {
			out.Error = "held"
			out.Snapshot = snapshot
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	var q Request
	if r.Method != "POST" || r.URL.Path != "/v1" || decode(r.Header.Get("X-Safe"), &q) != nil {
		respond(w, Reply{}, denied)
		return
	}
	if r.TLS == nil { // Only the private operator Unix socket serves plaintext.
		out, e := h.local(r.Context(), q)
		respond(w, out, e)
		return
	}
	cert := r.TLS.PeerCertificates[0]
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || time.Now().After(cert.NotAfter) {
		respond(w, Reply{}, denied)
		return
	}
	id := hash(pub)
	if q.Action == "join" {
		e := h.redeem(q.Token, id, q.Role, q.Name)
		respond(w, Reply{Device: id}, e)
		return
	}
	ctx, m, stop, e := h.start(r.Context(), id)
	if e != nil {
		respond(w, Reply{}, e)
		return
	}
	defer stop()
	var out Reply
	if (q.Action == "upload" || q.Action == "command" || q.Action == "probe") && m.Role == "node" && q.Offer != nil && r.ProtoMajor == 2 {
		q.Offer.Probe = q.Action == "probe"
		out, e = h.upload(ctx, id, m, *q.Offer, q.Action == "command", w, uploadStream{r.Body, r.Trailer})
	} else {
		out, e = h.operate(ctx, id, m, q, w)
	}
	if q.Action != "poll" {
		slog.Info("network request", "device", id, "member", m.Name, "action", q.Action, "source", q.Source, "success", e == nil)
	}
	if q.Action != "read" || e != nil {
		respond(w, out, e)
	}
}
