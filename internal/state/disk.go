// Package state owns local journals, disk reservations and process locks.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

// Journal and outbox writes are Safe's only scratch users. Serialize temporary
// reservations across processes on this coordinator, independently of job locks.
func Write(c *config.Config, path string, data []byte, create bool) error {
	if !config.Inside(filepath.Clean(path), c.Runtime.State) {
		return errors.New("state write outside state directory")
	}
	if err := os.MkdirAll(c.Runtime.State, 0700); err != nil {
		return err
	}
	f, e := os.OpenFile(filepath.Join(c.Runtime.State, "scratch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = unix.Flock(int(f.Fd()), unix.LOCK_EX); e != nil {
		return e
	}
	if e = checkDisk(c, int64(len(data))); e != nil {
		return e
	}
	return secret.Atomic(path, data, create)
}
func Reclaim(c *config.Config) error {
	// Do not recurse into user directories, follow symlinks or remove a journal.
	for _, d := range []string{c.Runtime.State, filepath.Join(c.Runtime.State, "ticks")} {
		paths, e := filepath.Glob(filepath.Join(d, ".safe-*"))
		if e != nil {
			return e
		}
		for _, p := range paths {
			st, e := os.Lstat(p)
			if e == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) > 24*time.Hour {
				if e = os.Remove(p); e != nil {
					return e
				}
			}
		}
	}
	return nil
}
func Lock(dir, name string, exclusive bool) (func(), error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	if e = unix.Flock(int(f.Fd()), mode|unix.LOCK_NB); e != nil {
		f.Close()
		return nil, fmt.Errorf("%s busy: %w", name, e)
	}
	return func() { f.Close() }, nil
}
func CheckDisk(c *config.Config) error { return checkDisk(c, -1) }

// A negative size probes free space without reserving a journal write.
func checkDisk(c *config.Config, size int64) error {
	for _, d := range []string{c.Runtime.Cache, c.Runtime.State} {
		if e := os.MkdirAll(d, 0700); e != nil {
			return e
		}
		n := int64(-1)
		if d == c.Runtime.State {
			n = size
		}
		if e := checkSpace(d, c.Limits, n); e != nil {
			return e
		}
	}
	return nil
}

func checkSpace(dir string, limits config.Limits, size int64) error {
	var fs unix.Statfs_t
	if e := unix.Statfs(dir, &fs); e != nil {
		return e
	}
	block := int64(fs.Bsize)
	reserve := config.Bytes(limits.Disk.Reserve)
	available := int64(fs.Bavail) * block
	if available < reserve || fs.Files > 0 && fs.Ffree < 16 {
		return errors.New("insufficient free space or inodes")
	}
	if size >= 0 {
		need := (size/block + 1) * block
		if need > config.Bytes(limits.Disk.Max) || available-need < reserve {
			return errors.New("insufficient scratch capacity")
		}
	}
	return nil
}
