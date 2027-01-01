package config

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func validURL(s string) bool {
	u, e := url.Parse(s)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" {
		return false
	}
	if u.Port() != "" {
		n, e := strconv.Atoi(u.Port())
		return e == nil && n >= 1 && n <= 65535
	}
	return true
}
func validRetries(n *int) bool {
	return n != nil && *n >= 0 && *n <= 10
}

func validTimeout(s string) bool {
	d, err := time.ParseDuration(s)
	return err == nil && d > 0
}

func validServerPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsAny(p, "*?[]\x00")
}

var deletionPercent = regexp.MustCompile(`^([0-9]|[1-9][0-9]|100)%$`)

func (c *Config) Validate() error {
	routes := map[string]bool{}
	if n := c.Node; n != nil {
		if n.Listen != "" {
			_, port, e := net.SplitHostPort(n.Listen)
			v, _ := strconv.Atoi(port)
			if e != nil || v < 1 || v > 65535 {
				return fmt.Errorf("node.listen: invalid address")
			}
		}
		if n.Parent != "" && (n.Network == "" || n.Name == n.Parent) || n.Network != "" && n.Listen != "" {
			return fmt.Errorf("node: choose a listener or a network member with an optional distinct parent")
		}
	}
	for name, v := range c.Receive {
		if c.Node == nil || c.Node.Listen == "" {
			return fmt.Errorf("receive: node.listen required")
		}
		if v.Concurrency < 1 || v.Concurrency > 128 {
			return fmt.Errorf("receive.%s.concurrency: expected a count from 1 to 128", name)
		}
		if _, ok := c.Stores[v.To]; !ok {
			return fmt.Errorf("receive.%s: unknown store", name)
		}
		if v.Restore != "" && (v.Restore == "/" || filepath.Clean(v.Restore) != v.Restore) {
			return fmt.Errorf("receive.%s: unsafe restore root", name)
		}
		for _, k := range v.Allow {
			if routes[k] || strings.HasPrefix(k, c.Node.Name+"/") {
				return fmt.Errorf("receive.%s: duplicate or self route %s", name, k)
			}
			routes[k] = true
		}
	}
	r := c.Runtime
	if _, e := time.LoadLocation(r.Timezone); e != nil {
		return fmt.Errorf("runtime.timezone: unknown zone")
	}
	for _, p := range []string{r.State, r.Cache, c.Keychain.File, c.Keychain.Identity} {
		if p == "/" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("runtime: invalid directory or key path")
		}
	}
	if Inside(r.State, r.Cache) || Inside(r.Cache, r.State) {
		return fmt.Errorf("runtime: overlapping state and cache")
	}
	if err := r.CheckKeychain(c.Keychain.File, c.Keychain.Identity); err != nil {
		return err
	}
	if Bytes(c.Limits.Disk.Max) <= 0 || Bytes(c.Limits.Disk.Reserve) <= 0 || Bytes(c.Limits.Bandwidth) < 0 {
		return fmt.Errorf("limits: invalid size")
	}
	if c.Limits.Concurrency < 1 {
		return fmt.Errorf("limits.concurrency: must be positive")
	}
	if !validRetries(c.Limits.Retries) {
		return fmt.Errorf("limits.retries: expected a count from 0 to 10")
	}
	if !validTimeout(c.Limits.Timeout) {
		return fmt.Errorf("limits.timeout: expected a positive duration")
	}
	if c.Share != nil {
		if !validURL(c.Share.URL) {
			return fmt.Errorf("share.url: invalid origin")
		}
		for i, k := range c.Share.Sources {
			source, ok := c.Sources[k]
			if source.Parent != "" {
				return fmt.Errorf("share.sources.%d: configure sharing for %q on the receiver", i, k)
			}
			if !ok && !routes[k] {
				return fmt.Errorf("share.sources.%d: unknown source %q", i, k)
			}
		}
	}
	if c.Recovery != nil {
		if _, ok := c.Stores[c.Recovery.To]; !ok {
			return fmt.Errorf("recovery.to: unknown store")
		}
	}
	for k, v := range c.Integrations {
		if v.Webhook != nil && !validURL(v.Webhook.URL) {
			return fmt.Errorf("integrations.%s.webhook.url: invalid endpoint", k)
		}
		if v.Heartbeat != nil {
			if _, e := time.ParseDuration(v.Heartbeat.Every); e != nil {
				return fmt.Errorf("integrations.%s.heartbeat.every: invalid duration", k)
			}
		}
	}
	now := time.Now()
	for k, st := range c.Stores {
		switch st.Repository.Block {
		case "1MiB", "2MiB", "4MiB", "8MiB", "16MiB", "32MiB", "64MiB":
		default:
			return fmt.Errorf("stores.%s.repository.block: unsupported block size", k)
		}
		if st.Verify != nil {
			if st.Verify.Parts < 1 || st.Verify.Parts > 256 {
				return fmt.Errorf("stores.%s.verify.parts: expected a count from 1 to 256", k)
			}
			if _, e := st.Verify.Schedule.Next(now); e != nil {
				return fmt.Errorf("stores.%s.verify.schedule: %w", k, e)
			}
		}
		for other, v := range c.Stores {
			if k != other && Overlap(st.S3, v.S3) {
				return fmt.Errorf("stores.%s: overlaps store %s", k, other)
			}
		}
	}
	for k, s := range c.Sources {
		f := func(key, msg string) error { return fmt.Errorf("sources.%s.%s: %s", k, key, msg) }
		if s.Tags < 0 {
			return f("tags", "must not be negative")
		}
		if s.Keep != nil && len(s.Keep) == 0 {
			return f("keep", "specify at least one retention rule")
		}
		for kind, count := range s.Keep {
			if !slices.Contains([]string{"last", "daily", "weekly", "monthly", "yearly"}, kind) {
				return f("keep."+kind, "unknown retention rule")
			}
			if count < 1 {
				return f("keep."+kind, "count must be positive")
			}
		}
		if s.Parent != "" {
			if c.Node == nil || c.Node.Parent == "" || s.To != "" {
				return f("to", "requires node.network and node.parent without a local destination")
			}
		} else if _, ok := c.Stores[s.To]; !ok {
			return f("to", "unknown store "+s.To)
		}
		if _, e := s.Schedule.Next(now); e != nil {
			return f("schedule", e.Error())
		}
		if !validRetries(s.Limits.Retries) {
			return f("limits.retries", "expected a count from 0 to 10")
		}
		if !validTimeout(s.Limits.Timeout) {
			return f("limits.timeout", "expected a positive duration")
		}
		if Bytes(s.Limits.Bandwidth) < 0 || Bytes(s.Guard.MinSize) < 0 {
			return f("limits", "invalid size")
		}
		if v := s.Guard.MaxDeletion; v != "" && !deletionPercent.MatchString(v) {
			return f("guard.max_deletion", "expected a percentage from 0% to 100%")
		}
		if s.Server != nil {
			if s.S3 != nil {
				return f("s3", "cannot combine server and s3 inputs")
			}
			v := s.Server
			if v.Local {
				if v.Host != "" || v.User != "" || v.Port != 0 || v.Identity != (Secret{}) {
					return f("server", "cannot combine local access and SSH settings")
				}
			} else if v.Host == "" {
				return f("server.host", "required for SSH access")
			} else if v.User != "" && strings.Contains(v.Host, "@") {
				return f("server.user", "login already specified in host")
			}
			for _, p := range append(append([]string{v.Root}, v.Include...), v.Exclude...) {
				if !validServerPath(p) {
					return f("server", "invalid path "+p)
				}
			}
			if slices.Contains(v.Exclude, "/") {
				return f("server.exclude", "cannot exclude the entire tree")
			}
			for _, p := range v.Mounts {
				if !validServerPath(p) || !Selected(p, v.Include, v.Exclude, true) {
					return f("server.mounts", "expected a selected absolute path")
				}
			}
			for _, p := range v.Include {
				if !Selected(p, nil, v.Exclude, false) {
					return f("server.include", "excluded path "+p)
				}
			}
		} else if s.S3 != nil {
			for _, st := range c.Stores {
				if Overlap(st.S3, *s.S3) {
					return f("s3", "source overlaps store")
				}
			}
			if len(s.S3.Include) > 0 {
				ok := false
				for _, p := range s.S3.Include {
					if s.S3.Select(s.S3.Prefix + p) {
						ok = true
					}
				}
				if !ok {
					return f("s3.include", "all prefixes excluded")
				}
			}
		} else {
			return f("server", "missing input")
		}
	}
	return nil
}
func Overlap(a, b S3) bool {
	return a.Bucket == b.Bucket && (strings.HasPrefix(a.Prefix, b.Prefix) || strings.HasPrefix(b.Prefix, a.Prefix))
}
func (s S3) Select(key string) bool {
	tail, ok := strings.CutPrefix(key, s.Prefix)
	if !ok {
		return false
	}
	for _, p := range s.Exclude {
		if strings.HasPrefix(tail, p) {
			return false
		}
	}
	for _, p := range s.Include {
		if strings.HasPrefix(tail, p) {
			return true
		}
	}
	return len(s.Include) == 0
}
