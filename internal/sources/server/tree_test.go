package server

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestRemoteTree(t *testing.T) {
	d := t.TempDir()
	ctx := t.Context()
	if e := os.Mkdir(d+"/a", 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(d+"/a/data", []byte("good"), 0600); e != nil {
		t.Fatal(e)
	}
	os.Link(d+"/a/data", d+"/hard")
	os.Symlink("a/data", d+"/sym")
	os.WriteFile(d+"/skip", []byte("secret"), 0600)
	b, _ := json.Marshal(request{1, d, nil, []string{"/skip"}})
	var buf bytes.Buffer
	if e := Read(ctx, bytes.NewReader(b), &buf); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(buf.Bytes(), []byte("secret")) {
		t.Fatal("excluded file")
	}
	raw := buf.Bytes()
	if e := receive(bytes.NewReader(raw[:len(raw)-1]), func(_ repo.Entry, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }); e == nil {
		t.Fatal("truncation accepted")
	}
	dest := t.TempDir() + "/restore"
	if e := Restore(ctx, dest, func(s Sink) error { return receive(&buf, s) }); e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile(dest + "/sym")
	if e != nil || string(got) != "good" {
		t.Fatal(e)
	}
	x, _ := os.Stat(dest + "/hard")
	y, _ := os.Stat(dest + "/a/data")
	if !os.SameFile(x, y) {
		t.Fatal("lost link")
	}
}

func TestUnixPathValidation(t *testing.T) {
	for _, name := range []string{".", "a", "a/\xff", "x\xfe/\x80", `a\b`} {
		if !validTreePath(name) {
			t.Errorf("rejected %q", name)
		}
	}
	for _, name := range []string{"", "/", "/\xff", "..", "../\xff", "a/../x", "x/.", "./name", "a//b", "a/", "a\x00b"} {
		if validTreePath(name) {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestSymlinkMtime(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	external := t.TempDir() + "/target"
	ok(t, os.WriteFile(external, nil, 0600))
	before, err := os.Stat(external)
	ok(t, err)
	ok(t, os.Mkdir(src+"/dir", 0700))
	links := map[string]string{"/dir/dangling": "missing", "/absolute": external, "/loop": "loop"}
	stamp := unix.NsecToTimespec(946684800123456789)
	for path, target := range links {
		ok(t, os.Symlink(target, src+path))
		ok(t, unix.UtimesNanoAt(unix.AT_FDCWD, src+path, []unix.Timespec{stamp, stamp}, unix.AT_SYMLINK_NOFOLLOW))
	}
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return Capture(t.Context(), config.Server{Root: src}, s) }))
	for path := range links {
		want, err := os.Lstat(src + path)
		ok(t, err)
		got, err := os.Lstat(dest + path)
		ok(t, err)
		if !got.ModTime().Equal(want.ModTime()) {
			t.Errorf("%s mtime %v, want %v", path, got.ModTime(), want.ModTime())
		}
	}
	after, err := os.Stat(external)
	ok(t, err)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("external symlink target modified")
	}
}

func TestRejectInvalidDarwinACL(t *testing.T) {
	d := t.TempDir() + "/restore"
	err := Restore(t.Context(), d, func(s Sink) error {
		return s(repo.Entry{Path: []byte("."), Kind: "dir", Mode: 0700, UID: os.Getuid(), GID: os.Getgid(), DarwinACL: []byte{1}}, nil)
	})
	bad(t, err)
}

func TestCaptureSkipsPrivateDirectoryAfterRename(t *testing.T) {
	root := t.TempDir()
	ok(t, os.Mkdir(root+"/private", 0700))
	ok(t, os.WriteFile(root+"/private/key", []byte("private"), 0600))
	info, err := os.Stat(root + "/private")
	ok(t, err)
	ok(t, os.Rename(root+"/private", root+"/moved"))
	access := Access{Server: config.Server{Local: true, Root: root}, Private: []os.FileInfo{info}}
	var stream bytes.Buffer
	ok(t, access.Capture(t.Context(), func(entry repo.Entry, r io.Reader) error {
		if string(entry.Path) != "." {
			t.Fatalf("captured private path %s", entry.Path)
		}
		return WriteEntry(&stream, entry, r)
	}))
	if stream.Len() == 0 {
		t.Fatal("missing root")
	}
}

func TestCaptureFailsWhenListedFileDisappears(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b"} {
		ok(t, os.WriteFile(root+"/"+name, nil, 0600))
	}
	err := Capture(t.Context(), config.Server{Root: root}, func(entry repo.Entry, _ io.Reader) error {
		if string(entry.Path) == "a" {
			ok(t, os.Remove(root+"/b"))
		}
		return nil
	})
	if !os.IsNotExist(err) {
		t.Fatalf("expected missing file error, got %v", err)
	}
}

func TestReadOnlyAttributeRestore(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()+"/restore"
	const name = "user.safe.note"
	value := []byte("git object")
	ok(t, os.WriteFile(src+"/pack", []byte("data"), 0600))
	if e := unix.Lsetxattr(src+"/pack", name, value, 0); e == unix.ENOTSUP {
		t.Skip("extended attributes unavailable")
	} else {
		ok(t, e)
	}
	ok(t, os.Chmod(src+"/pack", 0444))
	ok(t, Restore(t.Context(), dest, func(s Sink) error {
		return Capture(t.Context(), config.Server{Root: src}, s)
	}))
	info, e := os.Stat(dest + "/pack")
	ok(t, e)
	got, e := attrs(dest + "/pack")
	ok(t, e)
	if info.Mode().Perm() != 0444 || !bytes.Equal(got[name], value) {
		t.Fatalf("restored %o, attribute %q", info.Mode().Perm(), got[name])
	}
}
