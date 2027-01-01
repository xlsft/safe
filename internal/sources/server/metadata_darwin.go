package server

import (
	"os"
	"path/filepath"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func openSymlink(root *os.Root, rel string) (*os.File, error) {
	// Root.OpenFile adds O_NOFOLLOW, which conflicts with O_SYMLINK.
	parent, err := root.OpenFile(filepath.Dir(rel), unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(rel), unix.O_SYMLINK|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), rel), nil
}

func captureMetadata(f *os.File, ent *repo.Entry) error {
	var err error
	ent.Attrs, err = fileAttrs(f)
	if err != nil {
		return err
	}
	ent.DarwinACL, err = fileACL(f)
	return err
}

func setFileAttr(f *os.File, _ bool, key string, b []byte) error {
	return unix.Fsetxattr(int(f.Fd()), key, b, 0)
}
