// Package state owns local journals, disk reservations and process locks.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/sys/unix"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

// Journal and outbox writes are Safe's only scratch users. Serialize temporary
// reservations across processes on this coordinator, independently of job locks.
func Write(c *config.Config, path string, data []byte, create bool) error {
	return write(c, path, data, create, 0)
}

var ErrQueueFull = errors.New("queue full")

// Enqueue checks capacity under the same interprocess lock as file creation.
func Enqueue(c *config.Config, path string, data []byte, limit int) error {
	return write(c, path, data, true, limit)
}

func write(c *config.Config, path string, data []byte, create bool, limit int) error {
	if !config.Inside(filepath.Clean(path), c.Runtime.State) {
		return errors.New("state write outside state directory")
	}
	return withScratch(c, func(dir string) error {
		if e := checkDisk(c, int64(len(data))); e != nil {
			return e
		}
		if limit > 0 {
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if len(entries) >= limit {
				return ErrQueueFull
			}
		}
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return e
		}
		tmp, e := os.CreateTemp(dir, "write-")
		if e != nil {
			return e
		}
		return secret.CommitTemp(tmp, path, data, create)
	})
}

func withScratch(c *config.Config, use func(string) error) error {
	dir := filepath.Join(c.Runtime.State, ".safe-scratch")
	if err := os.MkdirAll(dir, 0700); err != nil {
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
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected private scratch directory")
	}
	return use(dir)
}

var scratchName = regexp.MustCompile(`^write-[0-9]{1,10}$`)

func Reclaim(c *config.Config) error {
	// Legacy .safe-* files alongside journals are indistinguishable from user
	// files. Only inspect our private staging directory, under the writer lock.
	return withScratch(c, func(dir string) error {
		entries, e := os.ReadDir(dir)
		if e != nil {
			return e
		}
		paths := secret.Paths(c)
		var failures error
		for _, entry := range entries {
			if !scratchName.MatchString(entry.Name()) {
				continue
			}
			st, e := entry.Info()
			if e != nil || !st.Mode().IsRegular() || time.Since(st.ModTime()) <= 24*time.Hour {
				continue
			}
			if protected(paths, st) {
				continue
			}
			failures = errors.Join(failures, os.Remove(filepath.Join(dir, entry.Name())))
		}
		return failures
	})
}

func protected(paths []string, st os.FileInfo) bool {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err == nil && os.SameFile(st, info) || err != nil && !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

func Lock(dir, name string, exclusive bool) (func(), error) {
	f, err := LockFile(dir, name, exclusive)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// LockFile returns the locked file for callers that must pass it to a child.
// Close releases the lock only after the last inherited descriptor is gone.
func LockFile(dir, name string, exclusive bool) (*os.File, error) {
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
		if errors.Is(e, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s %w: %w", name, ErrBusy, e)
		}
		return nil, fmt.Errorf("lock %s: %w", name, e)
	}
	return f, nil
}

// ErrBusy identifies contention on a nonblocking job lock.
var ErrBusy = errors.New("busy")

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
