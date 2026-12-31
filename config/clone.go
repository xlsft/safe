package config

import (
	"maps"
	"slices"
)

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func (s S3) clone() S3 {
	s.Include = slices.Clone(s.Include)
	s.Exclude = slices.Clone(s.Exclude)
	return s
}

// Clone returns an independent, editable snapshot, including the original
// recovery plan and parent destinations omitted from JSON.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.original = slices.Clone(c.original)
	out.Node = copyPtr(c.Node)
	out.Receive = maps.Clone(c.Receive)
	for name, r := range out.Receive {
		r.Allow = slices.Clone(r.Allow)
		out.Receive[name] = r
	}
	out.Limits.Retries = copyPtr(c.Limits.Retries)
	out.Recovery = copyPtr(c.Recovery)
	out.Metrics = copyPtr(c.Metrics)
	out.Share = copyPtr(c.Share)
	if out.Share != nil {
		out.Share.Sources = slices.Clone(c.Share.Sources)
	}
	out.Stores = maps.Clone(c.Stores)
	for name, st := range out.Stores {
		st.S3 = st.S3.clone()
		st.Verify = copyPtr(st.Verify)
		out.Stores[name] = st
	}
	out.Sources = maps.Clone(c.Sources)
	for name, s := range out.Sources {
		s.Keep = maps.Clone(s.Keep)
		if s.Limits.Retries == c.Limits.Retries {
			s.Limits.Retries = out.Limits.Retries
		} else {
			s.Limits.Retries = copyPtr(s.Limits.Retries)
		}
		if s.S3 != nil {
			s.S3 = new(s.S3.clone())
		}
		if v := copyPtr(s.Server); v != nil {
			v.Include = slices.Clone(v.Include)
			v.Exclude = slices.Clone(v.Exclude)
			v.Mounts = slices.Clone(v.Mounts)
			v.Hooks.Before = slices.Clone(v.Hooks.Before)
			v.Hooks.After = slices.Clone(v.Hooks.After)
			s.Server = v
		}
		out.Sources[name] = s
	}
	out.Integrations = maps.Clone(c.Integrations)
	for name, v := range out.Integrations {
		v.Telegram = copyPtr(v.Telegram)
		v.Webhook = copyPtr(v.Webhook)
		v.Heartbeat = copyPtr(v.Heartbeat)
		v.Events = slices.Clone(v.Events)
		out.Integrations[name] = v
	}
	return &out
}
