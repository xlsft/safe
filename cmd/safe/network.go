package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/network"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/state"
	"golang.org/x/term"
)

type login struct {
	Profile  network.Profile
	Identity network.Identity
}

func tokenInput(pin string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Invitation: ")
		b, e := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return verified(b, e, pin)
	}
	b, e := secret.Read(os.Stdin, 16<<10)
	return verified(b, e, pin)
}
func verified(b []byte, e error, pin string) (string, error) {
	token := strings.TrimSpace(string(b))
	if e == nil && pin != "" {
		e = network.CheckTicket(token, pin)
	}
	return token, e
}
func saveLogin(ctx context.Context, endpoint, pin string, out io.Writer) error {
	token, e := tokenInput(pin)
	if e != nil {
		return e
	}
	chain, dir, e := secret.ClientFiles()
	if e != nil {
		return e
	}
	unlock, e := state.Lock(dir, "login", true)
	if e != nil {
		return e
	}
	defer unlock()
	if _, e = os.Stat(chain.File); os.IsNotExist(e) {
		if e = chain.Init(); e != nil {
			return e
		}
	}
	if _, e = chain.Entries(); e != nil {
		return e
	}
	id := network.NewIdentity()
	profile, e := network.Activate(ctx, token, endpoint, id, nil)
	if e != nil {
		return e
	}
	b, _ := json.Marshal(login{profile, id})
	if e = chain.Put(profile.Network, b); e != nil {
		return e
	}
	if e = secret.Atomic(filepath.Join(dir, "current"), []byte(profile.Network), false); e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(network.Reply{Network: profile.Network, Device: id.ID()})
}
func clientProfile(name string) (*network.Client, error) {
	chain, d, e := secret.ClientFiles()
	if e != nil {
		return nil, e
	}
	if name == "" {
		b, e := secret.File(filepath.Join(d, "current"), true)
		if e != nil {
			return nil, errors.New("no network selected, use safe login")
		}
		name = string(b)
	}
	b, e := chain.Resolve(config.Secret{Key: name})
	if e != nil {
		return nil, e
	}
	var l login
	if json.Unmarshal(b, &l) != nil || l.Profile.Network != name {
		return nil, errors.New("invalid network profile")
	}
	return network.Connect(l.Profile, l.Identity)
}
func profiles(action, name string, out io.Writer) error {
	chain, dir, e := secret.ClientFiles()
	if e != nil {
		return e
	}
	if action == "use" {
		if name == "" {
			return errors.New("network name required")
		}
		if _, e = clientProfile(name); e != nil {
			return e
		}
		return secret.Atomic(filepath.Join(dir, "current"), []byte(name), false)
	}
	m, e := chain.Entries()
	if e != nil {
		return e
	}
	names := []string{}
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return json.NewEncoder(out).Encode(names)
}
func accessDuration(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		d, e := time.ParseDuration(n + "h")
		if e != nil || d <= 0 || d > 3650*time.Hour {
			return 0, errors.New("invalid access duration")
		}
		return d * 24, nil
	}
	return time.ParseDuration(s)
}

type netFlags struct {
	on, allow, device, access, profile, pin string
	remote                                  bool
}

func (f netFlags) handles(cmd, first string) bool {
	switch cmd {
	case "login", "network", "node", "nodes", "user", "members", "status", "download":
		return true
	case "run", "snapshots", "holds", "share", "approve", "reject", "restore":
		return strings.Contains(first, "/")
	case "prune", "shares", "revoke":
		return f.remote
	}
	return false
}
func (f netFlags) execute(ctx context.Context, out io.Writer, cmd string, arg func(int) string, path, ttl, sub, into string, all, apply bool) error {
	first := arg(0)
	if cmd == "login" {
		return saveLogin(ctx, first, f.pin, out)
	}
	if cmd == "network" && (first == "ls" || first == "use") {
		return profiles(first, arg(1), out)
	}
	q := network.Request{Action: cmd, Source: first, All: all, Apply: apply, Path: sub}
	switch cmd {
	case "restore", "share", "download":
		q.Source, q.Selector, _ = strings.Cut(first, "@")
	case "prune", "run", "status", "snapshots", "holds", "approve", "reject":
		if strings.Contains(first, "@") {
			return fmt.Errorf("%s does not accept a snapshot selector", cmd)
		}
	}
	var c *network.Client
	var e error
	if ttl != "" {
		q.TTL, e = time.ParseDuration(ttl)
		if e != nil || q.TTL <= 0 {
			return errors.New("invalid ttl")
		}
	}
	switch cmd {
	case "network", "user", "node":
		q.Action = first
		q.Name = arg(1)
		q.Source = f.on
		q.Device = f.device
		switch first {
		case "create", "identity", "join", "admin":
			if cmd != "network" {
				return errors.New("use safe network")
			}
			cfg, e := config.Load(path)
			if e != nil {
				return e
			}
			if cfg.Node == nil {
				return errors.New("node is disabled")
			}
			c = network.Local(cfg)
			if first == "join" {
				q.Token, e = tokenInput(f.pin)
				if e != nil {
					return e
				}
				q.Path = arg(1)
			}
			if first == "admin" {
				q.Action = "invite"
				q.Role = "admin"
				q.Name = "admin"
				q.Access = 365 * 24 * time.Hour
				q.TTL = 15 * time.Minute
			}
		case "invite":
			q.Role = "node"
			if cmd == "user" {
				q.Role = "user"
				q.Allow = strings.Split(f.allow, ",")
			}
			if ttl == "" {
				q.TTL = 15 * time.Minute
			}
			q.Access, e = accessDuration(f.access)
			if e != nil {
				return e
			}
			if q.Role == "node" && f.device == "" {
				return errors.New("node invitation requires --id")
			}
			if q.Role == "user" && (f.on == "" || f.allow == "") {
				return errors.New("user invitation requires --on and --allow")
			}
		case "revoke":
			q.Device = arg(1)
		default:
			return errors.New("unknown network operation")
		}
	case "approve", "reject":
		q.Selector = arg(1)
	case "revoke":
		q.Action = "unshare"
		q.Device = first
	case "download":
		q.Action = "read"
	}
	if c == nil {
		c, e = clientProfile(f.profile)
		if e != nil {
			return e
		}
	}
	if q.Action == "read" {
		// Fail fast for existing paths. The create-only link at commit also
		// protects a file published by another process during the download.
		if _, e := os.Lstat(into); e == nil {
			return &os.PathError{Op: "open", Path: into, Err: os.ErrExist}
		} else if !os.IsNotExist(e) {
			return e
		}
		file, e := os.CreateTemp(filepath.Dir(into), ".safe-")
		if e != nil {
			return e
		}
		reply, e := c.Do(ctx, q, file)
		if e != nil {
			return errors.Join(e, file.Close(), os.Remove(file.Name()))
		}
		if e = secret.CommitTemp(file, into, nil, true); e != nil || reply.Omitted == nil {
			return e
		}
		return json.NewEncoder(out).Encode(reply)
	}
	reply, e := c.Do(ctx, q, nil)
	if e != nil {
		return e
	}
	if reply.Token != "" {
		_, e = fmt.Fprintln(out, reply.Token)
		return e
	}
	return json.NewEncoder(out).Encode(reply)
}
