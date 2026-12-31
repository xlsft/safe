package secret

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"filippo.io/age"
	"github.com/xlsft/safe/config"
)

func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func reject(t *testing.T, e error) {
	t.Helper()
	if e == nil {
		t.Fatal("expected error")
	}
}
func TestBoundedSecrets(t *testing.T) {
	_, e := Read(iotest.ErrReader(io.ErrClosedPipe), 10)
	reject(t, e)
	_, e = Read(strings.NewReader("toolong"), 6)
	reject(t, e)
	d := t.TempDir()
	path := d + "/value"
	check(t, Atomic(path, []byte("secret-value"), true))
	var cfg config.Config
	cfg.Defaults()
	chain := From(&cfg)
	b, e := chain.Resolve(config.Secret{File: path})
	check(t, e)
	if string(b) != "secret-value" {
		t.Fatal("wrong value")
	}
	check(t, os.Chmod(path, 0644))
	_, e = chain.Resolve(config.Secret{File: path})
	reject(t, e)
	_, e = Public(d + "/absent")
	reject(t, e)
	_, e = Public(path)
	reject(t, e)
	id, e := age.GenerateX25519Identity()
	check(t, e)
	check(t, Atomic(path, []byte(id.Recipient().String()), false))
	pub, e := Public(path)
	check(t, e)
	msg, e := Seal([]byte("private"), pub)
	check(t, e)
	_, e = Seal([]byte("private"))
	reject(t, e)
	_, e = Open(msg[:8], id)
	reject(t, e)
	t.Setenv("SAFE_VALUE", "sentinel")
	b, e = chain.Resolve(config.Secret{Env: "SAFE_VALUE"})
	check(t, e)
	if string(b) != "sentinel" {
		t.Fatal("missing environment secret")
	}
	t.Setenv("SAFE_VALUE", " ")
	_, e = chain.Resolve(config.Secret{Env: "SAFE_VALUE"})
	reject(t, e)
	_, e = File(d, true)
	reject(t, e)
	if _, e = Identity([]byte("secret-value")); e == nil || strings.Contains(e.Error(), "secret-value") {
		t.Fatal("invalid secret disclosed")
	}
}
func TestBrokenBundle(t *testing.T) {
	d := t.TempDir()
	c := Chain{File: d + "/chain", Key: d + "/key"}
	reject(t, c.Put("", nil))
	reject(t, c.Put("test", []byte("test")))
	check(t, Atomic(c.Key, []byte("invalid"), true))
	reject(t, c.Init())
	_, e := c.Entries()
	reject(t, e)
	id, e := age.GenerateX25519Identity()
	check(t, e)
	check(t, Atomic(c.Key, []byte(id.String()), false))
	_, e = c.Entries()
	reject(t, e)
	bad, e := Seal([]byte("null"), id.Recipient())
	check(t, e)
	check(t, Atomic(c.File, bad, true))
	_, e = c.Entries()
	reject(t, e)
	check(t, os.Remove(c.File))
	check(t, os.Remove(c.Key))
	check(t, c.Init())
	_, e = c.Resolve(config.Secret{Key: "missing"})
	reject(t, e)
	reject(t, c.Put("oversize", make([]byte, 13<<20)))
	entries, e := c.Entries()
	check(t, e)
	if len(entries) != 0 {
		t.Fatal("failed write replaced bundle")
	}
}
func TestAtomicRefusesInvalidDestination(t *testing.T) {
	d := t.TempDir()
	p := d + "/existing"
	check(t, Atomic(p, []byte("first"), true))
	reject(t, Atomic(p, []byte("second"), true))
	reject(t, Atomic(p+"/child", nil, false))
	reject(t, Atomic(d, nil, false))
	b, e := os.ReadFile(p)
	check(t, e)
	if !bytes.Equal(b, []byte("first")) {
		t.Fatal("lost original")
	}
	files, e := os.ReadDir(d)
	check(t, e)
	if len(files) != 1 {
		t.Fatal("temporary file leaked")
	}
}

type failingFile struct {
	stage  string
	closed bool
}

func (f *failingFile) Write(p []byte) (int, error) {
	switch f.stage {
	case "write":
		return 0, io.ErrClosedPipe
	case "short":
		return 0, nil
	}
	return len(p), nil
}
func (f *failingFile) Sync() error {
	if f.stage == "sync" {
		return io.ErrClosedPipe
	}
	return nil
}
func (f *failingFile) Close() error {
	f.closed = true
	if f.stage == "close" {
		return io.ErrClosedPipe
	}
	return nil
}
func TestDurableWrite(t *testing.T) {
	for _, stage := range []string{"write", "short", "sync", "close"} {
		f := &failingFile{stage: stage}
		reject(t, writeDurable(f, []byte("data")))
		if !f.closed {
			t.Errorf("%s: file left open", stage)
		}
	}
	d := t.TempDir()
	reject(t, syncDir(d+"/absent"))
	f, e := os.Open(d)
	check(t, e)
	check(t, f.Close())
	_, e = readRegular(f, true)
	reject(t, e)
}

type capped struct{ n int }

func (w *capped) Write(p []byte) (int, error) {
	if len(p) > w.n {
		return 0, io.ErrClosedPipe
	}
	w.n -= len(p)
	return len(p), nil
}
func TestSealWriteErrors(t *testing.T) {
	id, e := age.GenerateX25519Identity()
	check(t, e)
	for _, n := range []int{8192, 128 << 10} {
		reject(t, sealTo(&capped{4096}, make([]byte, n), id.Recipient()))
	}
}

func TestWriteFailurePreservesPreviousGeneration(t *testing.T) {
	d := t.TempDir()
	dest := d + "/keychain"
	check(t, Atomic(dest, []byte("old"), true))
	tmp, e := os.CreateTemp(d, ".safe-")
	check(t, e)
	check(t, tmp.Close())
	reject(t, CommitTemp(tmp, dest, []byte("partial"), false))
	b, e := os.ReadFile(dest)
	check(t, e)
	if string(b) != "old" {
		t.Fatal("partial keychain exposed")
	}
	if _, e := os.Stat(tmp.Name()); !os.IsNotExist(e) {
		t.Fatal("temporary file left behind")
	}
}
