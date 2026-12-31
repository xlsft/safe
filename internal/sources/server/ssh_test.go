package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// A loopback peer accepts one ephemeral key and only the fixed Safe command.
func TestOpenSSH(t *testing.T) {
	if os.Getenv("SAFE_TEST_SSH") == "" {
		t.Skip("set SAFE_TEST_SSH=1 for a local OpenSSH test")
	}
	for label, name := range map[string]string{"plain": "state", "spaces": "state dir", "long": strings.Repeat("s", 120)} {
		t.Run(label, func(t *testing.T) {
			base, err := os.MkdirTemp("/tmp", "safe-ssh-")
			ok(t, err)
			defer os.RemoveAll(base)
			state := filepath.Join(base, name)
			ok(t, os.Mkdir(state, 0700))
			t.Setenv("SSH_AUTH_SOCK", "/nonexistent")
			testOpenSSH(t, state)
			if os.Getenv("SSH_AUTH_SOCK") != "/nonexistent" {
				t.Fatal("changed the parent agent")
			}
		})
	}
}

func testOpenSSH(t *testing.T, state string) {
	binary, e := exec.LookPath("ssh")
	if e != nil {
		t.Fatal(e)
	}
	d := t.TempDir()
	listen, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listen.Close()
	port := listen.Addr().(*net.TCPAddr).Port
	_, host, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(host)
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	allowed, _ := ssh.NewPublicKey(pub)
	block, e := ssh.MarshalPrivateKey(key, "test")
	if e != nil {
		t.Fatal(e)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if m.User() == "test" && bytes.Equal(k.Marshal(), allowed.Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected identity")
	}}
	cfg.AddHostKey(signer)
	write := func(name, s string) {
		if e := os.WriteFile(filepath.Join(d, name), []byte(s), 0700); e != nil {
			t.Fatal(e)
		}
	}
	write("hosts", fmt.Sprintf("[127.0.0.1]:%d %s", port, ssh.MarshalAuthorizedKey(signer.PublicKey())))
	write("ssh", fmt.Sprintf("#!/bin/sh\nprintf %%s \"$SSH_AUTH_SOCK\" > \"$SOCKET_LOG\"\nexec %q -F /dev/null -o UserKnownHostsFile=%q -o GlobalKnownHostsFile=/dev/null \"$@\"\n", binary, filepath.Join(d, "hosts")))
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	t.Setenv("SOCKET_LOG", filepath.Join(d, "socket"))
	input := t.TempDir()
	if e = os.WriteFile(input+"/data", []byte("via ssh"), 0600); e != nil {
		t.Fatal(e)
	}
	ctx := t.Context()
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			socket, e := listen.Accept()
			if e != nil {
				return e
			}
			defer socket.Close()
			socket.SetDeadline(time.Now().Add(10 * time.Second))
			conn, chans, requests, e := ssh.NewServerConn(socket, cfg)
			if e != nil {
				return e
			}
			defer conn.Close()
			go ssh.DiscardRequests(requests)
			channel, ok := <-chans
			if !ok {
				return io.EOF
			}
			ch, reqs, e := channel.Accept()
			if e != nil {
				return e
			}
			defer ch.Close()
			for req := range reqs {
				var data struct{ Command string }
				if req.Type != "exec" || ssh.Unmarshal(req.Payload, &data) != nil || data.Command != "safe read" {
					req.Reply(false, nil)
					continue
				}
				req.Reply(true, nil)
				if e = Read(ctx, ch, ch); e != nil {
					return e
				}
				_, e = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				if e != nil {
					return e
				}
				// Keep the transport alive until OpenSSH acknowledges channel close.
				if e = ch.Close(); e != nil {
					return e
				}
				ssh.DiscardRequests(reqs)
				return nil
			}
			return io.ErrUnexpectedEOF
		}()
	}()
	access := Access{Dir: state, Server: config.Server{Host: "test@127.0.0.1", Port: port, Root: input, Identity: config.Secret{Key: "test"}}, Resolve: func(config.Secret) ([]byte, error) { return pem.EncodeToMemory(block), nil }}
	var got bytes.Buffer
	e = access.Capture(ctx, func(v repo.Entry, r io.Reader) error {
		if v.Kind == "file" {
			_, e := io.Copy(&got, r)
			return e
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	sock, err := os.ReadFile(filepath.Join(d, "socket"))
	ok(t, err)
	if len(sock) == 0 || string(sock) == "/nonexistent" {
		t.Fatalf("unexpected child agent %q", sock)
	}
	if _, err := os.Stat(filepath.Dir(string(sock))); !os.IsNotExist(err) {
		t.Fatalf("temporary socket directory remained: %v", err)
	}
	if e = <-done; e != nil || got.String() != "via ssh" {
		t.Fatalf("%v %q", e, got.String())
	}
}

func TestPrivateAgentLifetime(t *testing.T) {
	d, err := os.MkdirTemp("/tmp", "safe ssh-")
	ok(t, err)
	defer os.RemoveAll(d)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	ok(t, err)
	block, err := ssh.MarshalPrivateKey(key, "test")
	ok(t, err)
	a := Access{
		Dir:     d + "/missing",
		Server:  config.Server{Host: "test", Identity: config.Secret{Key: "test"}},
		Resolve: func(config.Secret) ([]byte, error) { return pem.EncodeToMemory(block), nil },
	}
	t.Setenv("PATH", d)
	ok(t, os.WriteFile(d+"/ssh", []byte("#!/bin/sh\nprintf %s \"$SSH_AUTH_SOCK\"\n"), 0700))
	if err := a.Capture(t.Context(), discard); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing state directory: %v", err)
	}
	a.Dir = d
	var socket string
	var conn net.Conn
	failure := errors.New("simulated interrupted capture")
	err = a.ssh(t.Context(), "safe read", nil, func(rd io.Reader) error {
		b, err := io.ReadAll(rd)
		if err != nil {
			return err
		}
		socket = string(b)
		dir, err := os.Stat(filepath.Dir(socket))
		if err != nil {
			return err
		}
		if dir.Mode().Perm() != 0700 {
			return errors.New("unprotected agent directory")
		}
		conn, err = net.DialTimeout("unix", socket, time.Second)
		if err != nil {
			return err
		}
		if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if _, err = agent.NewClient(conn).List(); err != nil {
			return err
		}
		return failure
	})
	if conn != nil {
		defer conn.Close()
	}
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatal("agent client remained connected after capture failure", err)
	}
	if _, err := os.Stat(filepath.Dir(socket)); !os.IsNotExist(err) {
		t.Fatal("private socket remained on disk", err)
	}
}
