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
	for _, name := range []string{"system.posix_acl_default", "system.posix_acl_access"} {
		if err := unix.Lremovexattr(path, name); err != nil && err != unix.ENODATA && err != unix.ENOTSUP {
			return fmt.Errorf("remove inherited %s: %w", name, err)
		}
		if _, err := unix.Lgetxattr(path, name, nil); err != unix.ENODATA && err != unix.ENOTSUP {
			return fmt.Errorf("cannot confirm removal of inherited %s", name)
		}
	}
	return nil
}
