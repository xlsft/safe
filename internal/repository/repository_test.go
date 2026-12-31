package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

type memory map[string][]byte

func (m memory) Get(_ context.Context, k string, limit int64) ([]byte, error) {
	if v, ok := m[k]; ok {
		return v, nil
	}
	return nil, ErrMissing
}
func (m memory) Head(ctx context.Context, k string) error { _, e := m.Get(ctx, k, 0); return e }
func (m memory) Create(_ context.Context, k string, b []byte) error {
	if _, ok := m[k]; ok {
		return ErrExists
	}
	m[k] = bytes.Clone(b)
	return nil
}
func (m memory) Delete(_ context.Context, k string) error { delete(m, k); return nil }
func (m memory) Walk(_ context.Context, p string, f func(string, time.Time) error) error {
	for k := range m {
		if strings.HasPrefix(k, p) {
			if e := f(k, time.Now()); e != nil {
				return e
			}
		}
	}
	return nil
}
func TestRecovery(t *testing.T) {
	ctx := t.Context()
	a, _ := age.GenerateX25519Identity()
	b, _ := age.GenerateX25519Identity()
	var c config.Store
	c.Repository.Block = "1MiB"
	c.Repository.Deduplication = "store"
	c.Repository.Compression = "auto"
	m := memory{}
	if e := Init(ctx, m, c, a.Recipient(), b.Recipient()); e != nil {
		t.Fatal(e)
	}
	r, e := Open(ctx, m, c, a)
	if e != nil {
		t.Fatal(e)
	}
	failed(t, r.CheckRecovery(a.Recipient()))
	must(t, r.CheckRecovery(b.Recipient()))
	payload := bytes.Repeat([]byte("data"), 600000)
	capture := func(name string) Snapshot {
		w := r.Begin(ctx, "web", "server", "selection", Nonce())
		if e := w.Add(Entry{Path: []byte(name), Kind: "file", Size: int64(len(payload))}, bytes.NewReader(payload)); e != nil {
			t.Fatal(e)
		}
		s, e := w.Finish()
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	s, e := r.Commit(ctx, capture("test"), "")
	if e != nil {
		t.Fatal(e)
	}
	candidate := capture("different")
	if candidate.Uploaded != 0 || candidate.Reused != candidate.Bytes {
		t.Fatal("dedup failed")
	}
	var src config.Source
	src.Guard.MaxDeletion = "30%"
	reason, e := r.Guard(ctx, candidate, src)
	if e != nil || reason != "max_deletion" {
		t.Fatal(reason, e)
	}
	if _, e = r.Commit(ctx, candidate, reason); e != nil {
		t.Fatal(e)
	}
	c.Repository.Block = "8MiB"
	r, e = Open(ctx, m, c, b)
	if e != nil {
		t.Fatal(e)
	}
	for _, tag := range []string{"latest", s.Tag, s.ID} {
		v, e := r.Resolve(ctx, "web", tag, 1)
		if e != nil || v.ID != s.ID {
			t.Fatal(tag, e)
		}
	}
	if e = r.Each(ctx, s, func(v Entry, rd io.Reader) error {
		p, e := io.ReadAll(rd)
		if !bytes.Equal(p, payload) {
			t.Fatal("bad restore")
		}
		return e
	}); e != nil {
		t.Fatal(e)
	}
	for k, v := range m {
		if strings.Contains(k, "/blocks/") {
			v[5] ^= 1
			break
		}
	}
	if !errors.Is(r.Check(ctx, s, 0, 1), ErrCorrupt) {
		t.Fatal("corruption accepted")
	}
}

func TestLegacyEnvelopeAllowsRestoreButCannotConfirmRecipient(t *testing.T) {
	ctx := t.Context()
	a, e := age.GenerateX25519Identity()
	must(t, e)
	b, e := age.GenerateX25519Identity()
	must(t, e)
	var c config.Store
	c.Repository.Block = "1MiB"
	// The v0.1 and v0.2 envelope format did not identify its recipients.
	k := struct {
		ID                  string
		Encryption, Content []byte
	}{Nonce(), make([]byte, 32), make([]byte, 32)}
	raw, e := json.Marshal(k)
	must(t, e)
	sealed, e := secret.Seal(raw, a.Recipient(), b.Recipient())
	must(t, e)
	d := descriptor{1, k.ID, c.Repository.Deduplication, hash(sealed)}
	data, e := json.Marshal(d)
	must(t, e)
	m := memory{descriptorPath: data, "v1/keys/" + d.Envelope + ".age": sealed}
	writer, e := Open(ctx, m, c, a)
	must(t, e)
	s := publish(t, writer, capture(t, writer, "web", "file"), "")
	reader, e := Open(ctx, m, c, b)
	must(t, e)
	must(t, reader.Check(ctx, s, 0, 1))
	if e = writer.CheckRecovery(b.Recipient()); e == nil || !strings.Contains(e.Error(), "legacy") {
		t.Fatalf("expected unverified legacy recipient, got %v", e)
	}
}
