package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

func ok(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func bad(t *testing.T, e error) {
	t.Helper()
	if e == nil {
		t.Fatal("expected failure")
	}
}
func TestMountSelection(t *testing.T) {
	d := t.TempDir()
	file := d + "/mounts"
	_, e := mountInventory("/", file, false)
	ok(t, e)
	_, e = loadMounts("/", d)
	bad(t, e)
	ok(t, os.WriteFile(file, []byte("invalid\n"), 0600))
	_, e = loadMounts("/", file)
	bad(t, e)
	ok(t, os.WriteFile(file, []byte(`1 0 1:1 / /data rw - ext4 dev rw
2 1 1:2 / /data/boot rw - vfat dev rw
3 1 1:3 / /data/temp\040files rw - tmpfs tmp rw
4 1 1:4 /sub /data/bind rw - ext4 dev rw
5 1 1:5 / /other rw - proc proc rw
`), 0600))
	skip, e := loadMounts("/data", file)
	ok(t, e)
	if !skip["/data/temp files"] || !skip["/data/bind"] || len(skip) != 4 || skip["/data"] || skip["/data/boot"] {
		t.Fatal(skip)
	}
}
func TestChangingAttributes(t *testing.T) {
	for _, mode := range []string{"empty", "unsupported", "size", "list", "get", "changed", "success"} {
		list := func(_ string, b []byte) (int, error) {
			if mode == "unsupported" {
				return 0, unix.ENOTSUP
			}
			if mode == "empty" {
				return 0, nil
			}
			if mode == "size" || mode == "list" && b != nil {
				return 0, unix.ERANGE
			}
			copy(b, "a\x00")
			return 2, nil
		}
		get := func(_, name string, b []byte) (int, error) {
			if mode == "get" || mode == "changed" && b != nil {
				return 0, unix.ERANGE
			}
			copy(b, "xyz")
			return 3, nil
		}
		m, e := readAttrs("path", list, get)
		switch mode {
		case "empty", "unsupported":
			ok(t, e)
			if len(m) != 0 {
				t.Fatal(m)
			}
		case "success":
			ok(t, e)
			if string(m["a"]) != "xyz" {
				t.Fatal(m)
			}
		default:
			bad(t, e)
		}
	}
}
func discard(_ repo.Entry, rd io.Reader) error {
	if rd == nil {
		return nil
	}
	_, e := io.Copy(io.Discard, rd)
	return e
}
func TestCaptureRejection(t *testing.T) {
	ctx := t.Context()
	d := t.TempDir()
	f := d + "/file"
	ok(t, os.Mkdir(d+"/other", 0700))
	ok(t, os.WriteFile(f, []byte("x"), 0600))
	ok(t, unix.Mkfifo(d+"/pipe", 0600))
	bad(t, Capture(ctx, config.Server{Root: f}, discard))
	bad(t, Capture(ctx, config.Server{Root: d + "/absent"}, discard))
	v := config.Server{Root: d, Include: []string{"/file"}}
	ok(t, Access{Server: config.Server{Root: d, Local: true}}.Capture(ctx, discard))
	ok(t, Capture(ctx, v, discard))
	bad(t, Capture(ctx, config.Server{Root: d, Include: []string{"/missing"}}, discard))
	stop, cancel := context.WithCancel(ctx)
	cancel()
	bad(t, Capture(stop, v, discard))
	for _, mode := range []string{"write", "close", "resize"} {
		e := Capture(ctx, v, func(entry repo.Entry, rd io.Reader) error {
			if entry.Kind != "file" {
				return nil
			}
			switch mode {
			case "write":
				return io.ErrClosedPipe
			case "close":
				return rd.(*os.File).Close()
			default:
				return os.Truncate(f, 2)
			}
		})
		bad(t, e)
	}
}
func TestRestoreRejectsBadTrees(t *testing.T) {
	d := t.TempDir()
	ctx := t.Context()
	ent := func(k, n string) repo.Entry {
		return repo.Entry{Path: []byte(n), Kind: k, Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}
	}
	base := ent("dir", ".")
	file := ent("file", "x")
	sub := ent("dir", "a")
	malformed := ent("file", "malformed")
	malformed.Size = 1
	hard := ent("hardlink", "link")
	hard.Link = []byte("missing")
	dirty := hard
	dirty.Link = []byte("./x")
	sym := ent("symlink", "x")
	sym.Link = []byte("destination")
	invalid := ent("dir", "bad")
	invalid.Attrs = map[string][]byte{"bad\x00attr": {1}}
	for idx, seq := range [][]repo.Entry{
		{file}, {base, ent("file", "../escape")}, {base, ent("file", "unknown/path")}, {base, ent("unknown", "x")},
		{base, hard}, {base, file, dirty}, {base, file, sym}, {base, file, file}, {base, sub, file, sub}, {base, malformed}, {base, invalid}, {base, invalid, file},
	} {
		e := Restore(ctx, t.TempDir()+"/out", func(s Sink) error {
			for _, v := range seq {
				if e := s(v, strings.NewReader("")); e != nil {
					return e
				}
			}
			return nil
		})
		if e == nil {
			t.Errorf("seq %v accepted", idx)
		}
	}
	bad(t, Restore(ctx, d, nil))
	bad(t, Restore(ctx, "relative", nil))
	canceled, stop := context.WithCancel(ctx)
	stop()
	bad(t, Restore(canceled, d+"/out", func(s Sink) error { return s(base, nil) }))
	f, e := os.CreateTemp(d, "data")
	ok(t, e)
	ok(t, writeFile(f, bytes.NewReader(make([]byte, 102400)), 102400))
	info, e := f.Stat()
	ok(t, e)
	if info.Size() != 102400 {
		t.Fatal(info.Size())
	}
	ok(t, f.Close())
	bad(t, writeFile(f, strings.NewReader("x"), 1))
	bad(t, writeFile(f, strings.NewReader("\x00"), 1))
}

type faultWriter struct{ left int }

func (w *faultWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		return 0, io.ErrClosedPipe
	}
	w.left -= len(p)
	return len(p), nil
}
func TestWireErrors(t *testing.T) {
	ctx := t.Context()
	bad(t, Read(ctx, iotest.ErrReader(io.ErrClosedPipe), io.Discard))
	bad(t, Read(ctx, strings.NewReader("{}"), io.Discard))
	b, e := json.Marshal(request{Version: 1, Root: t.TempDir()})
	ok(t, e)
	for _, n := range []int{0, 5, 9} {
		bad(t, Read(ctx, bytes.NewReader(b), &faultWriter{n}))
	}
	for _, raw := range []string{"", "SAFE1\x00\x00\x00\x00extra", "SAFE1\xff\xff\xff\xff", "SAFE1\x00\x00\x00\x10xx", "SAFE1\x00\x00\x00\x01?"} {
		bad(t, receive(strings.NewReader(raw), discard))
	}
	v, e := json.Marshal(repo.Entry{Path: []byte("ok"), Kind: "file", Size: 4})
	ok(t, e)
	var buf bytes.Buffer
	buf.WriteString("SAFE1")
	ok(t, binary.Write(&buf, binary.BigEndian, uint32(len(v))))
	buf.Write(v)
	for _, sink := range []Sink{func(repo.Entry, io.Reader) error { return nil }, func(repo.Entry, io.Reader) error { return io.ErrClosedPipe }} {
		bad(t, receive(bytes.NewReader(buf.Bytes()), sink))
	}
}
func TestShellBoundaries(t *testing.T) {
	d := t.TempDir()
	ctx := t.Context()
	a := Access{Dir: d, Server: config.Server{Host: "fixture", User: "reader"}}
	t.Setenv("PATH", d)
	bad(t, a.Capture(ctx, discard))
	bad(t, a.Hook(ctx, []string{"relative"}))
	ok(t, os.WriteFile(d+"/ssh", []byte("#!/bin/sh\nfor arg do :; done\nprintf '%s' \"$arg\" > \"$SAFE_CAPTURE\"\n"), 0700))
	t.Setenv("SAFE_CAPTURE", d+"/args")
	ok(t, a.Hook(ctx, []string{"/bin/echo", "one's value"}))
	data, e := os.ReadFile(d + "/args")
	ok(t, e)
	if string(data) != "'/bin/echo' 'one'\\''s value'" {
		t.Fatalf("bad quoting %q", data)
	}
	bad(t, a.Capture(ctx, discard))
	a.Server.Identity = config.Secret{Key: "test"}
	a.Resolve = func(config.Secret) ([]byte, error) { return nil, errors.New("denied") }
	bad(t, a.Capture(ctx, discard))
	a.Resolve = func(config.Secret) ([]byte, error) { return []byte("not a key"), nil }
	bad(t, a.Capture(ctx, discard))
	_, key, e := ed25519.GenerateKey(rand.Reader)
	ok(t, e)
	block, e := ssh.MarshalPrivateKey(key, "test")
	ok(t, e)
	a.Resolve = func(config.Secret) ([]byte, error) { return pem.EncodeToMemory(block), nil }
	a.Dir = d + "/missing"
	bad(t, a.Capture(ctx, discard))
	a.Dir = d + "/" + strings.Repeat("a", 120)
	ok(t, os.Mkdir(a.Dir, 0700))
	bad(t, a.Capture(ctx, discard))
	a.Server.Local = true
	ok(t, a.Hook(ctx, nil))
	ok(t, a.Hook(ctx, []string{"/bin/echo", "one"}))
}

func TestSourceReplacement(t *testing.T) {
	d := t.TempDir()
	root, e := os.OpenRoot(d)
	ok(t, e)
	defer root.Close()
	ok(t, os.WriteFile(d+"/a", []byte("original"), 0600))
	info, e := root.Stat("a")
	ok(t, e)
	ok(t, root.Rename("a", "old"))
	bad(t, captureFile(root, "a", info, repo.Entry{}, discard))
	ok(t, os.WriteFile(d+"/a", []byte("replacement"), 0600))
	bad(t, captureFile(root, "a", info, repo.Entry{}, discard))
}
func TestMetadataFailure(t *testing.T) {
	dest := t.TempDir() + "/new"
	e := Restore(t.Context(), dest, func(s Sink) error {
		for _, name := range []string{".", "dir"} {
			if e := s(repo.Entry{Path: []byte(name), Kind: "dir", UID: os.Getuid(), GID: os.Getgid()}, nil); e != nil {
				return e
			}
		}
		return os.Remove(dest + "/dir")
	})
	if !os.IsNotExist(e) {
		t.Fatal(e)
	}
}
func TestExtendedAttributes(t *testing.T) {
	d := t.TempDir()
	if e := unix.Lsetxattr(d, "user.safe", []byte("mark"), 0); e != nil {
		t.Skip(e)
	}
	dest := t.TempDir() + "/out"
	ok(t, Restore(t.Context(), dest, func(add Sink) error { return Capture(t.Context(), config.Server{Root: d}, add) }))
	got, e := attrs(dest)
	ok(t, e)
	if string(got["user.safe"]) != "mark" {
		t.Fatal("missing attribute")
	}
}

func TestInterruptedWalk(t *testing.T) {
	d := t.TempDir()
	perms := func(string) (map[string]bool, error) { return nil, os.ErrPermission }
	if e := captureTree(t.Context(), config.Server{Root: d}, discard, perms); !errors.Is(e, os.ErrPermission) {
		t.Fatal(e)
	}
	// Simulate an unreadable mount table even when tests run as root.
	ok(t, os.Symlink("loop", d+"/loop"))
	_, e := loadMounts("/", d+"/loop")
	bad(t, e)
	ok(t, os.Mkdir(d+"/child", 0755))
	e = Capture(t.Context(), config.Server{Root: d}, func(v repo.Entry, _ io.Reader) error {
		if string(v.Path) == "child" {
			return os.Remove(d + "/child")
		}
		return nil
	})
	if !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	large := repo.Attributes{"huge": make([]byte, repo.MaxEntryMetadata*3/4)}
	e = writeEntry(io.Discard, repo.Entry{Attrs: large}, nil)
	bad(t, e)
}

func TestCapturePreservesBinaryAttributeNames(t *testing.T) {
	const names = "user.raw\xff\x00user.raw\ufffd\x00"
	attrs, err := readAttrs("example", func(_ string, buf []byte) (int, error) {
		copy(buf, names)
		return len(names), nil
	}, func(_ string, name string, buf []byte) (int, error) {
		copy(buf, name)
		return len(name), nil
	})
	ok(t, err)
	var stream bytes.Buffer
	stream.WriteString("SAFE1")
	ok(t, WriteEntry(&stream, repo.Entry{Path: []byte("file"), Kind: "file", Attrs: attrs}, nil))
	ok(t, binary.Write(&stream, binary.BigEndian, uint32(0)))
	raw := stream.Bytes()
	ok(t, Receive(bytes.NewReader(raw), false, func(v repo.Entry, _ io.Reader) error {
		if len(v.Attrs) != 2 || string(v.Attrs["user.raw\xff"]) != "user.raw\xff" || string(v.Attrs["user.raw\ufffd"]) != "user.raw\ufffd" {
			t.Fatalf("attribute names collided: %q", v.Attrs)
		}
		return nil
	}))
	bad(t, Receive(bytes.NewReader(raw[:len(raw)-5]), false, discard))
}
