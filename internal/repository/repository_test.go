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
	failed(t, r.CheckRecovery(ctx, a.Recipient()))
	must(t, r.CheckRecovery(ctx, b.Recipient()))
	failed(t, r.ConfirmRecovery(ctx))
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

func TestLegacyEnvelopeConfirmation(t *testing.T) {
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
	if e = writer.CheckRecovery(ctx, b.Recipient()); e == nil || !strings.Contains(e.Error(), "legacy") {
		t.Fatalf("expected unverified legacy recipient, got %v", e)
	}

	// Confirming the working identity cannot authorize same-key exports.
	must(t, writer.ConfirmRecovery(ctx))
	failed(t, writer.CheckRecovery(ctx, a.Recipient()))
	failed(t, writer.CheckRecovery(ctx, b.Recipient()))
	must(t, reader.ConfirmRecovery(ctx))
	key := reader.confirmationKey(b.Recipient().String())
	first := bytes.Clone(m[key])
	must(t, reader.ConfirmRecovery(ctx))
	if len(first) == 0 || !bytes.Equal(first, m[key]) || bytes.Contains(first, []byte(b.Recipient().String())) {
		t.Fatal("confirmation must be encrypted and create-only")
	}
	must(t, writer.CheckRecovery(ctx, b.Recipient()))
	other, e := age.GenerateX25519Identity()
	must(t, e)
	failed(t, writer.CheckRecovery(ctx, other.Recipient()))
	_, e = Open(ctx, m, c, other)
	failed(t, e)

	// Another envelope for the same keyset does not inherit confirmation.
	next, e := secret.Seal(raw, a.Recipient(), b.Recipient())
	must(t, e)
	d.Envelope = hash(next)
	m[descriptorPath], e = json.Marshal(d)
	must(t, e)
	m["v1/keys/"+d.Envelope+".age"] = next
	reopened, e := Open(ctx, m, c, a)
	must(t, e)
	failed(t, reopened.CheckRecovery(ctx, b.Recipient()))
	m[reopened.confirmationKey(b.Recipient().String())] = first
	failed(t, reopened.CheckRecovery(ctx, b.Recipient()))

	m[key][0] ^= 1
	failed(t, writer.CheckRecovery(ctx, b.Recipient()))
	failed(t, reader.ConfirmRecovery(ctx))
	delete(m, key)
	must(t, writer.put(ctx, key, []byte("wrong")))
	failed(t, writer.CheckRecovery(ctx, b.Recipient()))
}
