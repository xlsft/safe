package server

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestRestoreDoesNotInheritPOSIXACL(t *testing.T) {
	// Linux POSIX ACL xattr version 2, with a named user and an access mask.
	acl := []byte{
		2, 0, 0, 0,
		1, 0, 7, 0, 255, 255, 255, 255, // owner
		2, 0, 5, 0, 42, 0, 0, 0, // uid 42
		4, 0, 0, 0, 255, 255, 255, 255, // owning group
		16, 0, 5, 0, 255, 255, 255, 255, // mask
		32, 0, 0, 0, 255, 255, 255, 255, // other
	}
	const access, defaults = "system.posix_acl_access", "system.posix_acl_default"
	parent, src := t.TempDir(), t.TempDir()
	if err := unix.Lsetxattr(parent, defaults, acl, 0); errors.Is(err, unix.ENOTSUP) {
		t.Skip("volume does not support POSIX ACLs")
	} else {
		ok(t, err)
	}
	ok(t, os.Mkdir(src+"/dir", 0750))
	ok(t, os.WriteFile(src+"/dir/plain", nil, 0640))
	ok(t, os.WriteFile(src+"/dir/granted", nil, 0640))
	ok(t, unix.Lsetxattr(src+"/dir/granted", "user.note", []byte("read only"), 0))
	ok(t, unix.Lsetxattr(src+"/dir/granted", access, acl, 0))
	ok(t, os.Chmod(src+"/dir/granted", 0440))
	// The source default ACL was installed after the children were created.
	ok(t, unix.Lsetxattr(src+"/dir", defaults, acl, 0))
	dest := parent + "/restored"
	bad(t, clearInheritedACL(dest))
	ok(t, Restore(t.Context(), dest, func(s Sink) error {
		return Capture(t.Context(), config.Server{Root: src}, s)
	}))
	for _, path := range []string{"", "/dir", "/dir/plain", "/dir/granted"} {
		want, err := attrs(src + path)
		ok(t, err)
		got, err := attrs(dest + path)
		ok(t, err)
		for _, key := range []string{access, defaults, "user.note"} {
			if !bytes.Equal(want[key], got[key]) {
				t.Errorf("%q %s = %x, want %x", path, key, got[key], want[key])
			}
		}
	}
}

func TestACLRestoreRejectsUnavailableDestination(t *testing.T) {
	path := t.TempDir() + "/gone"
	bad(t, clearInheritedACL(path))
	f, err := os.Create(path)
	ok(t, err)
	ok(t, f.Close())
	bad(t, restoreACL(f, repo.Entry{Attrs: repo.Attributes{accessACL: {2, 0, 0, 0}}}))
}
