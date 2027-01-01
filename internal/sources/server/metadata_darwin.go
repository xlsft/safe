package server

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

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
	attrs := securityAttrs()
	var buf [4 + refSize + fileSecPrefix + maxACL]byte
	_, _, errno := syscall.Syscall6(unix.SYS_FGETATTRLIST, f.Fd(),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	if errno != 0 {
		return errno
	}
	ent.DarwinACL, err = decodeDarwinACL(buf[:])
	return err
}
