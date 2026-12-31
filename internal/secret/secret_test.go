package secret

import (
	"bytes"
	"github.com/xlsft/safe/config"
	"os"
	"testing"
)

func TestChain(t *testing.T) {
	d := t.TempDir()
	c := Chain{File: d + "/bundle", Key: d + "/key"}
	if e := c.Init(); e != nil {
		t.Fatal(e)
	}
	if c.Init() == nil {
		t.Fatal("overwrote keys")
	}
	want := []byte("private-test-sentinel")
	if e := c.Put("name", want); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(c.File)
	if bytes.Contains(b, want) {
		t.Fatal("plaintext")
	}
	v, e := c.Resolve(config.Secret{Key: "name"})
	if e != nil || !bytes.Equal(v, want) {
		t.Fatal(e)
	}
	b[len(b)-1] ^= 1
	os.WriteFile(c.File, b, 0600)
	if _, e = c.Entries(); e == nil {
		t.Fatal("tamper")
	}
}
