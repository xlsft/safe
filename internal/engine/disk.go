package engine

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	"golang.org/x/sys/unix"
)

// Journal and outbox writes are Safe's only scratch users. Serialize temporary
// reservations across processes on this coordinator, independently of job locks.
func writeState(c *config.Config, path string, data []byte, create bool) error {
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
	if e = Disk(c); e != nil {
		return e
	}
	var fs unix.Statfs_t
	if e = unix.Statfs(c.Runtime.State, &fs); e != nil {
		return e
	}
	need := (int64(len(data))/int64(fs.Bsize) + 1) * int64(fs.Bsize)
	if need > config.Bytes(c.Limits.Disk.Max) || int64(fs.Bavail)*int64(fs.Bsize)-need < config.Bytes(c.Limits.Disk.Reserve) {
		return errors.New("insufficient scratch capacity")
	}
	return secret.Atomic(path, data, create)
}
func reclaim(c *config.Config) error {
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
