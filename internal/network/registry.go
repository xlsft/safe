// Package network joins independent Safe services without copying their plans.
package network

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/internal/secret"
)

var (
	denied = errors.New("network access denied")
	nameRE = regexp.MustCompile("^[a-z][a-z0-9_]{0,62}$")
	idRE   = regexp.MustCompile("^[0-9a-f]{64}$")
	rights = []string{"status", "snapshots", "run", "read", "share", "restore", "review", "prune", "members"}
)

func validSource(s string) bool {
	a, b, _ := strings.Cut(s, "/")
	return nameRE.MatchString(a) && nameRE.MatchString(b)
}
func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func encode(v any) string  { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
func decode(s string, v any) error {
	b, e := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if e != nil {
		return denied
	}
	return json.Unmarshal(b, v)
}

type Member struct {
	Name, Role, On string
	Allow          []string
	Until          time.Time
}

func (m Member) can(right, source string) bool {
	return m.Role == "admin" || m.Role == "user" && m.On == source && slices.Contains(m.Allow, right)
}
func (m Member) delegates(other Member) bool {
	if m.Role == "admin" {
		return true
	}
	if other.Role != "user" || !m.can("members", other.On) || other.Until.After(m.Until) {
		return false
	}
	for _, r := range other.Allow {
		if !m.can(r, other.On) {
			return false
		}
	}
	return true
}

type invitation struct {
	Member         Member
	Device, Issuer string
	Expires        time.Time
	Duration       time.Duration
}
type Job struct {
	ID, Issuer, Result string
	Expires, RunUntil  time.Time
}
type registry struct {
	Network string
	Members map[string]Member
	Invites map[string]invitation
	Jobs    map[string]Job
}
type registryFile struct {
	sync.Mutex
	path string
	data registry
	live map[string]map[*context.CancelFunc]bool
}

func openRegistry(path string) (*registryFile, error) {
	r := &registryFile{path: path, live: make(map[string]map[*context.CancelFunc]bool)}
	b, e := secret.File(path, true)
	if os.IsNotExist(e) {
		return r, nil
	}
	if e != nil || json.Unmarshal(b, &r.data) != nil || !nameRE.MatchString(r.data.Network) || r.data.Members == nil || r.data.Invites == nil || r.data.Jobs == nil {
		return nil, errors.New("invalid network registry")
	}
	return r, nil
}

// Serialize redemption, revocation and job delivery. Never acknowledge a
// mutation until the replacement file is durable.
func (r *registryFile) update(fn func(*registry) error) error {
	r.Lock()
	defer r.Unlock()
	return r.updateLocked(fn)
}
func (r *registryFile) updateLocked(fn func(*registry) error) error {
	d := r.data
	d.Members = maps.Clone(d.Members)
	d.Invites = maps.Clone(d.Invites)
	d.Jobs = maps.Clone(d.Jobs)
	now := time.Now()
	for k, i := range d.Invites {
		if !now.Before(i.Expires) {
			delete(d.Invites, k)
		}
	}
	for k := range d.Jobs {
		d.Jobs[k] = d.job(k)
	}
	if e := fn(&d); e != nil {
		return e
	}
	b, _ := json.Marshal(d)
	if len(b) > 16<<20 {
		return errors.New("network registry full")
	}
	if e := secret.Atomic(r.path, b, false); e != nil {
		return e
	}
	r.data = d
	for id, active := range r.live {
		if _, ok := d.Members[id]; !ok {
			for cancel := range active {
				(*cancel)()
			}
		}
	}
	return nil
}
func (r *registryFile) create(name string) error {
	return r.update(func(d *registry) error {
		if d.Network != "" || !nameRE.MatchString(name) {
			return denied
		}
		*d = registry{name, map[string]Member{}, map[string]invitation{}, map[string]Job{}}
		return nil
	})
}
func (r *registryFile) start(ctx context.Context, id string) (context.Context, Member, func(), error) {
	r.Lock()
	defer r.Unlock()
	m, ok := r.data.Members[id]
	if !ok || !time.Now().Before(m.Until) {
		return nil, m, nil, denied
	}
	child, cancel := context.WithDeadline(ctx, m.Until)
	if r.live[id] == nil {
		r.live[id] = map[*context.CancelFunc]bool{}
	}
	r.live[id][&cancel] = true
	return child, m, func() { cancel(); r.Lock(); defer r.Unlock(); delete(r.live[id], &cancel) }, nil
}

// job evaluates pending authority at the time of use, including on read-only
// polls and status requests between registry mutations.
func (d registry) job(source string) Job {
	j := d.Jobs[source]
	deadline := j.Expires
	if !j.RunUntil.IsZero() {
		deadline = j.RunUntil
	}
	if j.ID != "" && j.Result == "" && (!time.Now().Before(deadline) || !d.actor(j.Issuer).can("run", source)) {
		j.Result = "expired"
	}
	return j
}
func (d registry) actor(id string) Member {
	if id == "" {
		return Member{Role: "admin"}
	}
	m := d.Members[id]
	if !time.Now().Before(m.Until) {
		return Member{}
	}
	return m
}
func (r *registryFile) invite(issuer, token string, i invitation) error {
	return r.update(func(d *registry) error {
		m := i.Member
		if d.Network == "" || !nameRE.MatchString(m.Name) || i.Duration <= 0 || !time.Now().Before(i.Expires) {
			return denied
		}
		switch m.Role {
		case "node":
			if !idRE.MatchString(i.Device) {
				return denied
			}
		case "admin":
			if issuer != "" {
				return denied
			}
		case "user":
			if !(validSource(m.On) || nameRE.MatchString(m.On)) || len(m.Allow) == 0 {
				return denied
			}
			for _, p := range m.Allow {
				if !slices.Contains(rights, p) || p == "prune" && validSource(m.On) || p != "prune" && p != "members" && !validSource(m.On) {
					return denied
				}
			}
		default:
			return denied
		}
		i.Issuer = issuer
		m.Until = time.Now().Add(i.Duration)
		if !d.actor(issuer).delegates(m) {
			return denied
		}
		d.Invites[hash([]byte(token))] = i
		return nil
	})
}
func (r *registryFile) redeem(token, device, role, name string) error {
	return r.update(func(d *registry) error {
		k := hash([]byte(token))
		i, ok := d.Invites[k]
		m := i.Member
		if !ok || m.Role != role || m.Name != name || i.Device != "" && i.Device != device {
			return denied
		}
		if _, exists := d.Members[device]; exists && time.Now().Before(d.Members[device].Until) {
			return denied
		}
		for _, v := range d.Members {
			if m.Role == "node" && v.Role == "node" && v.Name == name && time.Now().Before(v.Until) {
				return denied
			}
		}
		m.Until = time.Now().Add(i.Duration)
		issuer := d.actor(i.Issuer)
		if issuer.Role == "user" && issuer.Until.Before(m.Until) {
			m.Until = issuer.Until
		}
		if !issuer.delegates(m) {
			return denied
		}
		d.Members[device] = m
		delete(d.Invites, k)
		return nil
	})
}
func (r *registryFile) revoke(actor, device string) error {
	return r.update(func(d *registry) error {
		m, ok := d.Members[device]
		if !ok || !d.actor(actor).delegates(m) {
			return denied
		}
		delete(d.Members, device)
		for k, i := range d.Invites {
			if i.Issuer == device || i.Device == device {
				delete(d.Invites, k)
			}
		}
		for k, j := range d.Jobs {
			if j.Issuer == device || m.Role == "node" && strings.HasPrefix(k, m.Name+"/") {
				delete(d.Jobs, k)
			}
		}
		return nil
	})
}
