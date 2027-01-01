package server

import (
	"fmt"
	"os"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func openSymlink(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, unix.O_PATH|unix.O_NOFOLLOW, 0)
}

func captureMetadata(f *os.File, ent *repo.Entry) error {
	var err error
	if os.FileMode(ent.Mode)&os.ModeSymlink != 0 {
		// O_PATH cannot be passed to fgetxattr. The proc magic link
		// resolves to the pinned inode, even for a dangling symlink.
		path := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
		ent.Attrs, err = readAttrs(path, unix.Listxattr, unix.Getxattr)
	} else {
		ent.Attrs, err = fileAttrs(f)
	}
	return err
}

func setFileAttr(f *os.File, link bool, key string, b []byte) error {
	if link {
		// As for capture, O_PATH requires the proc magic link.
		return unix.Setxattr(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), key, b, 0)
	}
	return unix.Fsetxattr(int(f.Fd()), key, b, 0)
}
