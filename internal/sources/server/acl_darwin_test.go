package server

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func readDarwinACL(path string) ([]byte, error) {
	f, err := os.OpenFile(path, unix.O_SYMLINK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return fileACL(f)
}

func TestDarwinACL(t *testing.T) {
	src, parent := t.TempDir(), t.TempDir()
	dest := parent + "/restore"
	ok(t, os.WriteFile(src+"/file", []byte("fixture"), 0600))
	ok(t, os.WriteFile(src+"/plain", nil, 0600))
	ok(t, os.Symlink("file", src+"/link"))
	ok(t, exec.Command("/bin/chmod", "+a", "everyone allow read", src+"/file").Run())
	ok(t, exec.Command("/bin/chmod", "+a", "everyone allow list", src).Run())
	ok(t, exec.Command("/bin/chmod", "+a", "everyone allow read,file_inherit,directory_inherit", parent).Run())
	acl := func(path string) []byte {
		b, err := exec.Command("/bin/ls", "-led", path).Output()
		ok(t, err)
		_, rules, _ := bytes.Cut(b, []byte("\n"))
		return rules
	}
	if len(acl(src+"/file")) == 0 || len(acl(src)) == 0 {
		t.Fatal("fixture lacks ACLs")
	}
	req, err := json.Marshal(request{Version: 1, Root: src})
	ok(t, err)
	var stream bytes.Buffer
	ok(t, Read(t.Context(), bytes.NewReader(req), &stream))
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return receive(&stream, s) }))
	for _, name := range []string{"", "/file", "/plain", "/link"} {
		want, got := acl(src+name), acl(dest+name)
		if !bytes.Equal(want, got) {
			t.Errorf("%q: got ACL %q, want %q", name, got, want)
		}
	}
	_, err = readDarwinACL("bad\x00")
	bad(t, err)
	_, err = readDarwinACL(src + "/missing")
	bad(t, err)
	rules, err := readDarwinACL(src + "/file")
	ok(t, err)
	f, err := os.Open(src + "/file")
	ok(t, err)
	ok(t, f.Close())
	bad(t, restoreACL(f, repo.Entry{DarwinACL: rules}))
	bad(t, restoreACL(f, repo.Entry{}))
}

func TestRejectMalformedDarwinSecurityAttributes(t *testing.T) {
	for _, buf := range [][]byte{
		nil,
		{12, 0, 0, 0, 8, 0, 0, 0, 1, 0, 0, 0},    // truncated attribute
		{12, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},    // offset inside attrreference
		{13, 0, 0, 0, 8, 0, 0, 0, 1, 0, 0, 0, 1}, // truncated kauth_filesec
	} {
		_, err := decodeDarwinACL(buf)
		bad(t, err)
	}
}
