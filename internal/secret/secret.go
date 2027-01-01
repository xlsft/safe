// Package secret handles local secrets. Errors never contain decrypted values.
package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"fmt"
	"github.com/xlsft/safe/config"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func Read(r io.Reader, max int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, max+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > max {
		return nil, errors.New("size limit exceeded")
	}
	return b, nil
}
func File(path string, private bool) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return readRegular(f, private)
}
func readRegular(f *os.File, private bool) ([]byte, error) {
	info, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || private && info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("expected a private regular file (0600): %s", f.Name())
	}
	return Read(f, 16<<20)
}
func Identity(b []byte) (*age.X25519Identity, error) {
	v, e := age.ParseX25519Identity(strings.TrimSpace(string(b)))
	if e != nil {
		return nil, errors.New("invalid age identity")
	}
	return v, nil
}
func Public(path string) (*age.X25519Recipient, error) {
	b, e := File(path, false)
	if e != nil {
		return nil, e
	}
	return age.ParseX25519Recipient(strings.TrimSpace(string(b)))
}
func Seal(data []byte, recipients ...age.Recipient) ([]byte, error) {
	var b bytes.Buffer
	if e := sealTo(&b, data, recipients...); e != nil {
		return nil, e
	}
	return b.Bytes(), nil
}
func sealTo(dst io.Writer, data []byte, recipients ...age.Recipient) error {
	w, e := age.Encrypt(dst, recipients...)
	if e != nil {
		return e
	}
	if _, e = w.Write(data); e != nil {
		return e
	}
	return w.Close()
}
func Open(data []byte, id age.Identity) ([]byte, error) {
	r, e := age.Decrypt(bytes.NewReader(data), id)
	if e != nil {
		return nil, errors.New("cannot unlock age envelope")
	}
	return Read(r, 16<<20)
}

// Atomic performs a durable replacement or a create-only link within one directory.
func Atomic(path string, b []byte, create bool) error {
	dir := filepath.Dir(path)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".safe-")
	if e != nil {
		return e
	}
	return CommitTemp(f, path, b, create)
}

// CommitTemp closes and removes the caller’s staging file on every return.
// The destination directory must exist on the same filesystem.
func CommitTemp(f *os.File, path string, b []byte, create bool) error {
	defer os.Remove(f.Name())
	var e error
	if e = writeDurable(f, b); e != nil {
		return e
	}
	if create {
		e = os.Link(f.Name(), path)
	} else {
		e = os.Rename(f.Name(), path)
	}
	if e != nil {
		return e
	}
	return syncDir(filepath.Dir(path))
}

type durableWriter interface {
	io.WriteCloser
	Sync() error
}

// Report writeback and close errors before making the replacement visible.
func writeDurable(f durableWriter, b []byte) (err error) {
	defer func() { err = errors.Join(err, f.Close()) }()
	n, err := f.Write(b)
	if err != nil {
		return err
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	return f.Sync()
}

func syncDir(dir string) error {
	d, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

type Chain struct {
	File, Key string
	runtime   config.Runtime
}

func From(c *config.Config) Chain {
	return Chain{File: c.Keychain.File, Key: c.Keychain.Identity, runtime: c.Runtime}
}
func (c Chain) Init() error {
	return c.InitWithEntries(context.Background(), nil)
}

// InitWithEntries creates a fresh identity and publishes the complete, verified
// keychain once. Neither file may already exist. A failure after the first
// write can leave the new identity in place.
func (c Chain) InitWithEntries(ctx context.Context, entries map[string][]byte) error {
	if err := c.runtime.CheckKeychain(c.File, c.Key); err != nil {
		return err
	}
	if _, e := os.Lstat(c.File); !errors.Is(e, os.ErrNotExist) {
		return errors.New("keychain already exists or inaccessible")
	}
	if entries == nil {
		entries = map[string][]byte{}
	}
	for name, value := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateEntry(name, value); err != nil {
			return err
		}
	}
	id, e := age.GenerateX25519Identity()
	if e != nil {
		return e
	}
	b, e := sealEntries(entries, id)
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = Atomic(c.Key, []byte(id.String()+"\n"), true); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	return Atomic(c.File, b, true)
}
func (c Chain) read() (map[string][]byte, *age.X25519Identity, error) {
	if err := c.runtime.CheckKeychain(c.File, c.Key); err != nil {
		return nil, nil, err
	}
	b, e := File(c.Key, true)
	if e != nil {
		return nil, nil, e
	}
	id, e := Identity(b)
	if e != nil {
		return nil, nil, e
	}
	b, e = File(c.File, true)
	if e != nil {
		return nil, nil, e
	}
	raw, e := Open(b, id)
	if e != nil {
		return nil, nil, e
	}
	var m map[string][]byte
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, nil, errors.New("invalid keychain")
	}
	return m, id, nil
}
func (c Chain) Entries() (map[string][]byte, error) { m, _, e := c.read(); return m, e }
func validateEntry(name string, v []byte) error {
	if name == "" || len(v) == 0 {
		return errors.New("empty key or secret")
	}
	return nil
}

func (c Chain) Put(name string, v []byte) error {
	if err := validateEntry(name, v); err != nil {
		return err
	}
	m, id, e := c.read()
	if e != nil {
		return e
	}
	m[name] = v
	b, e := sealEntries(m, id)
	if e != nil {
		return e
	}
	return Atomic(c.File, b, false)
}

func sealEntries(m map[string][]byte, id *age.X25519Identity) ([]byte, error) {
	b, e := json.Marshal(m)
	if e != nil {
		return nil, e
	}
	b, e = Seal(b, id.Recipient())
	if e != nil {
		return nil, e
	}
	if len(b) > 16<<20 {
		return nil, errors.New("keychain too large")
	}
	if _, e = Open(b, id); e != nil {
		return nil, e
	}
	return b, nil
}

type Resolver func(config.Secret) ([]byte, error)

// ResolverFor uses the supplied immutable keychain generation. File and
// environment references remain live. Never return shared secret buffers.
func (c Chain) ResolverFor(entries map[string][]byte) Resolver {
	return func(s config.Secret) ([]byte, error) {
		return c.resolve(s, entries)
	}
}

func (c Chain) Resolve(s config.Secret) ([]byte, error) {
	return c.resolve(s, nil)
}

func (c Chain) resolve(s config.Secret, entries map[string][]byte) ([]byte, error) {
	var b []byte
	var err error
	switch {
	case s.File != "":
		b, err = File(s.File, true)
	case s.Env != "":
		b = []byte(os.Getenv(s.Env))
	case s.Key != "" && entries != nil:
		b = bytes.Clone(entries[s.Key])
	case s.Key != "":
		var m map[string][]byte
		m, err = c.Entries()
		b = m[s.Key]
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, errors.New("secret unavailable")
	}
	return b, nil
}
