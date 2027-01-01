package engine

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSetupPlanMissingSSHIdentity(t *testing.T) {
	f := newArchive(t)
	path := f.dir + "/identity"
	c := f.plan(t, func(raw string) string {
		return strings.Replace(raw, "local: true", "host: 127.0.0.1, identity: {file: "+path+"}", 1)
	})
	must(t, os.WriteFile(f.dir+"/ssh", []byte("#!/bin/sh\n: > \"$0.called\"\nexit 1\n"), 0700))
	t.Setenv("PATH", f.dir+":"+os.Getenv("PATH"))
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	if _, err = a.Plan(t.Context(), "web"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing SSH identity: %v", err)
	}
	must(t, os.WriteFile(path, []byte("invalid"), 0600))
	if _, err = a.Plan(t.Context(), "web"); err == nil {
		t.Error("accepted malformed SSH identity")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	block, err := ssh.MarshalPrivateKey(key, "fixture")
	must(t, err)
	must(t, os.WriteFile(path, pem.EncodeToMemory(block), 0600))
	p, err := a.Plan(t.Context(), "web")
	must(t, err)
	if p.Repository == "" || p.Store != "archive" {
		t.Fatal(p)
	}
	if _, err := os.Stat(f.dir + "/ssh.called"); !os.IsNotExist(err) {
		t.Fatalf("unexpected SSH invocation: %v", err)
	}
}
