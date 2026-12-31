package server

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func makeRestoreRoot(path string) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	return clearInheritedACL(path)
}

// Directories receive their archived attributes after their children. Clear
// the new root first so no ACL from the destination propagates into the tree.
func clearInheritedACL(path string) error {
	for _, name := range []string{"system.posix_acl_default", accessACL} {
		if err := unix.Lremovexattr(path, name); err != nil && err != unix.ENODATA && err != unix.ENOTSUP {
			return fmt.Errorf("remove inherited %s: %w", name, err)
		}
		if _, err := unix.Lgetxattr(path, name, nil); err != unix.ENODATA && err != unix.ENOTSUP {
			return fmt.Errorf("cannot confirm removal of inherited %s", name)
		}
	}
	return nil
}

// An access ACL can itself remove owner write access, and chmod changes
// its mask. Install it after the ordinary attributes and final mode.
func restoreAccessACL(path string, attrs map[string][]byte) error {
	if acl, ok := attrs[accessACL]; ok {
		return unix.Lsetxattr(path, accessACL, acl, 0)
	}
	return nil
}
