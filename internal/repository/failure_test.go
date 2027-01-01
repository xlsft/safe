package repository

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/xlsft/safe/config"
)

var outage = errors.New("injected storage outage")

type brokenStore struct {
	memory
	op, match string
}

func (b brokenStore) fails(op, k string) bool { return op == b.op && strings.Contains(k, b.match) }
func (b brokenStore) Get(ctx context.Context, k string, n int64) ([]byte, error) {
	if b.fails("get", k) {
		return nil, outage
	}
	if b.fails("damage", k) {
		return []byte("truncated"), nil
	}
	return b.memory.Get(ctx, k, n)
}
func (b brokenStore) Head(ctx context.Context, k string) error {
	if b.fails("head", k) {
		return outage
	}
	if b.fails("stale", k) {
		return ErrMissing
	}
	return b.memory.Head(ctx, k)
}
func (b brokenStore) Create(ctx context.Context, k string, data []byte) error {
	if b.fails("create", k) {
		return outage
	}
	err := b.memory.Create(ctx, k, data)
	if b.fails("ack", k) {
		return outage
	}
	return err
}
func (b brokenStore) Delete(ctx context.Context, k string) error {
	if b.fails("delete", k) {
		return outage
	}
	return b.memory.Delete(ctx, k)
}
func (b brokenStore) Walk(ctx context.Context, p string, f func(string, time.Time) error) error {
	if b.fails("list", p) {
		return outage
	}
	return b.memory.Walk(ctx, p, f)
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func failed(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected failure")
	}
}
func fresh(t *testing.T) (*Repo, memory) {
	t.Helper()
	id, e := age.GenerateX25519Identity()
	must(t, e)
	var cfg config.Store
	cfg.Repository.Block = "1MiB"
	cfg.Repository.Deduplication = "store"
	cfg.Repository.Compression = "off"
	m := memory{}
	must(t, Init(t.Context(), m, cfg, id.Recipient()))
	r, e := Open(t.Context(), m, cfg, id)
	must(t, e)
	return r, m
}
func capture(t *testing.T, r *Repo, src string, files ...string) Snapshot {
	t.Helper()
	w := r.Begin(t.Context(), src, "server", "root", Nonce())
	for i, s := range files {
		must(t, w.Add(Entry{Path: []byte(fmt.Sprint(i)), Kind: "file", Size: int64(len(s))}, strings.NewReader(s)))
	}
	v, e := w.Finish()
	must(t, e)
	return v
}
func publish(t *testing.T, r *Repo, v Snapshot, reason string) Snapshot {
	t.Helper()
	s, e := r.Commit(t.Context(), v, reason)
	must(t, e)
	return s
}

func TestBootstrapFailures(t *testing.T) {
	ctx := t.Context()
	var c config.Store
	id, e := age.GenerateX25519Identity()
	must(t, e)
	for _, op := range []string{"head", "get", "create", "damage"} {
		b := brokenStore{memory{}, op, ""}
		failed(t, Init(ctx, b, c, id.Recipient()))
		if _, ok := b.memory[descriptorPath]; ok {
			t.Fatal("published descriptor after failed key write")
		}
	}
	m := memory{}
	failed(t, Init(ctx, m, c))
	_, e = Open(ctx, m, c, id)
	failed(t, e)
	must(t, Init(ctx, m, c, id.Recipient()))
	if !errors.Is(Init(ctx, m, c, id.Recipient()), ErrExists) {
		t.Fatal("reinitialized")
	}
	other, e := age.GenerateX25519Identity()
	must(t, e)
	_, e = Open(ctx, m, c, other)
	failed(t, e)
	for _, op := range []string{"get", "damage"} {
		_, e = Open(ctx, brokenStore{m, op, "keys/"}, c, id)
		failed(t, e)
	}
	var d descriptor
	must(t, json.Unmarshal(m[descriptorPath], &d))
	d.ID = "wrong"
	m[descriptorPath], e = json.Marshal(d)
	must(t, e)
	_, e = Open(ctx, m, c, id)
	failed(t, e)
	m[descriptorPath] = []byte("bad")
	_, e = Open(ctx, m, c, id)
	failed(t, e)
}
func TestBlockFormatsAndConcurrentCreate(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	data := bytes.Repeat([]byte("x"), 1024)
	r.Config.Repository.Compression = "max"
	block, n, e := r.putBlock(ctx, "s", data)
	must(t, e)
	if n >= len(data) {
		t.Fatal("compression ineffective")
	}
	r.Config.Repository.Compression = "off"
	r.Storage = brokenStore{m, "stale", ""}
	_, n, e = r.putBlock(ctx, "s", data)
	must(t, e)
	if n != 0 {
		t.Fatal("replaced existing block")
	}
	r.Storage = brokenStore{m, "ack", ""}
	must(t, r.put(ctx, "reconcile", []byte("first")))
	failed(t, r.put(ctx, "reconcile", []byte("other")))
	r.Storage = brokenStore{m, "head", ""}
	_, _, e = r.putBlock(ctx, "s", data)
	failed(t, e)
	r.Storage = m
	key := r.blockPath("s", block.ID)
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	_, e = z.Write(append(data, 42))
	must(t, e)
	must(t, z.Close())
	for _, payload := range [][]byte{nil, {2}, {1, 2}, {0, 1}, append([]byte{1}, zipped.Bytes()...), append([]byte{0}, bytes.Repeat([]byte("z"), len(data))...)} {
		delete(m, key)
		must(t, r.put(ctx, key, payload))
		if _, e = r.ReadBlock(ctx, "s", block); !errors.Is(e, ErrCorrupt) {
			t.Fatal(e)
		}
	}
	delete(m, key)
	_, e = r.ReadBlock(ctx, "s", block)
	failed(t, e)
	for _, v := range []Block{{"bad", 1}, {block.ID, 0}, {block.ID, maxBlock + 1}} {
		_, e = r.ReadBlock(ctx, "s", v)
		failed(t, e)
	}
}
func TestPublishAndGuardFailures(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	v := capture(t, r, "s", "payload")
	for _, match := range []string{"/tags/", "/commits/"} {
		r.Storage = brokenStore{m, "create", match}
		_, e := r.Commit(ctx, v, "")
		failed(t, e)
		if _, e = r.Resolve(ctx, "s", "latest", 2); !errors.Is(e, ErrMissing) {
			t.Fatal("published on error")
		}
	}
	r.Storage = m
	key := r.scope("s") + "tags/" + r.mac("source", []byte("s")) + "/" + v.ID[:12]
	delete(m, key)
	must(t, r.put(ctx, key, []byte("reserved")))
	v = publish(t, r, v, "")
	if v.Tag != v.ID[:13] {
		t.Fatal("ambiguous tag")
	}
	old := v
	newer := capture(t, r, "s", "second")
	newer.Completed = old.Completed
	newer = publish(t, r, newer, "")
	rows, e := r.History(ctx, "", false)
	must(t, e)
	if len(rows) != 2 || rows[0].ID < rows[1].ID {
		t.Fatal("tie order")
	}
	_, e = r.Resolve(ctx, "s", rows[1].Tag, 1)
	failed(t, e)
	var c config.Source
	for _, tc := range []struct {
		candidate   Snapshot
		min, reason string
	}{{Snapshot{}, "", "empty"}, {v, "20MB", "min_size"}, {v, "", ""}} {
		c.Guard.MinSize = tc.min
		why, e := r.Guard(ctx, tc.candidate, c)
		must(t, e)
		if why != tc.reason {
			t.Fatal(why)
		}
	}
	v.Selection = "other"
	reason, e := r.Guard(ctx, v, c)
	must(t, e)
	if reason != "selection_changed" {
		t.Fatal(reason)
	}
	r.Storage = brokenStore{m, "list", "commits"}
	_, e = r.Resolve(ctx, "s", "latest", 0)
	failed(t, e)
	_, e = r.Guard(ctx, v, c)
	failed(t, e)
	r.Storage = m
	k := r.record(newer, "commits")
	delete(m, k)
	must(t, r.put(ctx, k, []byte("{}")))
	_, e = r.History(ctx, "s", false)
	failed(t, e)
	for _, input := range []string{"bad", "../bad@latest", "node@"} {
		_, _, e = Split(input)
		failed(t, e)
	}
	a, b, e := Split("node@latest")
	must(t, e)
	if a != "node" || b != "latest" {
		t.Fatal(a, b)
	}
}
func TestHoldsAndRetirements(t *testing.T) {
	ctx := t.Context()
	for _, scope := range []string{"store", "source"} {
		t.Run(scope, func(t *testing.T) {
			r, m := fresh(t)
			r.Config.Repository.Deduplication = scope
			s := publish(t, r, capture(t, r, "web", "shared", "retired"), "")
			keep := publish(t, r, capture(t, r, "files", "shared"), "")
			active := []Snapshot{s, keep}
			expired := []Snapshot{s}
			must(t, r.CheckMany(ctx, active, 0, 1))
			hold := capture(t, r, "web", "candidate")
			hold.Baseline = s.ID
			hold = publish(t, r, hold, "guard")
			_, err := r.Retire(ctx, active, expired)
			failed(t, err)
			failed(t, r.Collect(ctx, active, 0))
			failed(t, r.Review(ctx, "web", "unknown", true))
			for _, match := range []string{"holds", "commits"} {
				r.Storage = brokenStore{m, "list", match}
				failed(t, r.Review(ctx, "web", hold.ID, true))
			}
			r.Storage = brokenStore{m, "get", "/blocks/"}
			failed(t, r.Review(ctx, "web", hold.ID, true))
			r.Storage = m
			must(t, r.Review(ctx, "web", hold.ID, true))
			active, err = r.History(ctx, "", false)
			must(t, err)
			stale := publish(t, r, capture(t, r, "web", "stale"), "guard")
			failed(t, r.Review(ctx, "web", stale.ID, true))
			must(t, r.Review(ctx, "web", stale.ID, false))
			for _, tc := range []struct{ op, key string }{{"list", "holds"}, {"head", "blocks"}, {"create", "retired"}} {
				if scope == "source" && tc.op == "list" {
					tc.key = "v1/"
				}
				r.Storage = brokenStore{m, tc.op, tc.key}
				_, err := r.Retire(ctx, active, expired)
				failed(t, err)
			}
			r.Storage = m
			live, err := r.Retire(ctx, active, expired)
			must(t, err)
			must(t, r.Collect(ctx, live, time.Hour))
			must(t, r.Check(ctx, s, 0, 1))
			for _, tc := range []struct{ op, key string }{{"list", "holds"}, {"list", "commits"}, {"get", "retired"}, {"get", "commits"}, {"delete", "blocks"}, {"head", "blocks"}} {
				if scope == "source" && tc.op == "list" {
					tc.key = "v1/"
				}
				r.Storage = brokenStore{m, tc.op, tc.key}
				failed(t, r.Collect(ctx, live, 0))
			}
			r.Storage = m
			must(t, r.Collect(ctx, live, 0))
			must(t, r.Collect(ctx, live, 0))
			failed(t, r.Check(ctx, s, 0, 1))
			must(t, r.Check(ctx, keep, 0, 1))
			must(t, r.Check(ctx, hold, 0, 1))
			if _, e := r.Resolve(ctx, "web", s.ID, 0); !errors.Is(e, ErrMissing) {
				t.Fatal("retired id resolved")
			}
			k := r.record(s, "retired")
			delete(m, k)
			must(t, r.put(ctx, k, []byte("wrong")))
			failed(t, r.Collect(ctx, live, 0))
		})
	}
}
func TestPageBoundaries(t *testing.T) {
	ctx := t.Context()
	r, m := fresh(t)
	w := r.Begin(ctx, "web", "s3", "bucket", Nonce())
	w.SetPrefix("data/")
	entries := 8200
	for i := 0; i < entries; i++ {
		must(t, w.Add(Entry{Kind: "object", Path: []byte(fmt.Sprint(i))}, nil))
	}
	s, e := w.Finish()
	must(t, e)
	_, e = w.Finish()
	failed(t, e)
	failed(t, w.Add(Entry{}, nil))
	pages := 0
	must(t, r.Refs(ctx, s, func(string) error { pages++; return nil }))
	if pages < 3 {
		t.Fatal(pages)
	}
	publish(t, r, s, "")
	var cfg config.Source
	cfg.Guard.MaxDeletion = "1%"
	reason, e := r.Guard(ctx, s, cfg)
	must(t, e)
	if reason != "" {
		t.Fatal(reason)
	}
	r.Storage = brokenStore{m, "get", s.First}
	_, e = r.Guard(ctx, s, cfg)
	failed(t, e)
	r.Storage = m
	v := capture(t, r, "web", "abcd")
	for i := 1; i <= 3; i++ {
		n := 0
		err := r.Refs(ctx, v, func(string) error {
			n++
			if i == n {
				return outage
			}
			return nil
		})
		if !errors.Is(err, outage) {
			t.Fatal(err)
		}
	}
	failed(t, r.Each(ctx, v, func(_ Entry, _ io.Reader) error { return outage }))
	must(t, r.Each(ctx, v, func(_ Entry, rd io.Reader) error { _, e := io.ReadFull(rd, make([]byte, 1)); return e }))
}

func TestInitLostDescriptorResponse(t *testing.T) {
	ctx := t.Context()
	id, err := age.GenerateX25519Identity()
	must(t, err)
	var cfg config.Store
	st := brokenStore{memory{}, "ack", descriptorPath}
	must(t, Init(ctx, st, cfg, id.Recipient()))
	first, err := Open(ctx, st, cfg, id)
	must(t, err)
	// A concurrent initializer that missed the winning write must still lose.
	st.op = "stale"
	if err := Init(ctx, st, cfg, id.Recipient()); !errors.Is(err, ErrExists) {
		t.Fatal("conflicting descriptor accepted", err)
	}
	after, err := Open(ctx, st, cfg, id)
	must(t, err)
	if after.ID != first.ID {
		t.Fatal("changed identity after conflict")
	}
}

func TestInitRejectsDamagedRecoveryReadback(t *testing.T) {
	ctx := t.Context()
	id, err := age.GenerateX25519Identity()
	must(t, err)
	st := brokenStore{memory{}, "damage", "v1/recovery/"}
	err = InitWithID(ctx, st, config.Store{}, Nonce(), []byte("sealed bundle"), id.Recipient())
	if !errors.Is(err, ErrCorrupt) || !errors.Is(st.Head(ctx, descriptorPath), ErrMissing) {
		t.Fatalf("expected an unpublished repository after recovery readback mismatch: %v", err)
	}
}

func (r *Repo) putBlock(ctx context.Context, src string, b []byte) (Block, int, error) {
	return r.writeBlock(ctx, src, b, nil)
}
