// Package server captures local Linux trees and restores into fresh directories.
package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

type Sink func(repo.Entry, io.Reader) error

func mounts(root string) (map[string]bool, error) {
	return mountInventory(root, "/proc/self/mountinfo", runtime.GOOS == "linux")
}

func mountInventory(root, table string, required bool) (map[string]bool, error) {
	entries, err := loadMounts(root, table)
	if !required && os.IsNotExist(err) {
		return map[string]bool{}, nil
	}
	return entries, err
}
func loadMounts(root, table string) (map[string]bool, error) {
	stacks := make(map[string]map[string]mountPoint)
	ids := make(map[string]bool)
	f, e := os.Open(table)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	seen := false
	for sc.Scan() {
		seen = true
		a, b, ok := strings.Cut(sc.Text(), " - ")
		// mountinfo escapes ASCII spaces in paths but preserves Unicode whitespace.
		fields := strings.Split(a, " ")
		fsType, _, _ := strings.Cut(b, " ")
		if !ok || len(fields) < 6 || fsType == "" {
			return nil, errors.New("invalid mountinfo")
		}
		p := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\").Replace(fields[4])
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errors.New("invalid mount path")
		}
		if !config.Inside(root, p) && !config.Inside(p, root) {
			continue
		}
		id, parent := fields[0], fields[1]
		ids[id] = true
		if stacks[p] == nil {
			stacks[p] = make(map[string]mountPoint)
		}
		// A requested root is always walked, including a mounted volume or bind root.
		skip := !config.Inside(root, p)
		switch fsType {
		case "ext2", "ext3", "ext4", "btrfs", "xfs", "zfs", "vfat", "exfat", "f2fs", "ntfs", "ntfs3", "jfs", "bcachefs":
			if fields[3] == "/" || fsType == "btrfs" {
				skip = false
			}
		}
		stacks[p][parent] = mountPoint{id: id, skip: skip}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !seen {
		return nil, errors.New("empty mount table")
	}
	return visibleMounts(root, stacks, ids), nil
}
func attrs(path string) (map[string][]byte, error) {
	return readAttrs(path, unix.Llistxattr, unix.Lgetxattr)
}
func readAttrs(path string, list func(string, []byte) (int, error), get func(string, string, []byte) (int, error)) (map[string][]byte, error) {
	n, e := list(path, nil)
	if errors.Is(e, unix.ENOTSUP) {
		return nil, nil
	}
	if e != nil || n == 0 {
		return nil, e
	}
	// Check the raw list and cumulative values before allocation. A resource
	// fork can be much larger than a metadata frame, even before base64.
	const maxAttrs = 5 << 20
	if n < 0 || n > maxAttrs {
		return nil, fmt.Errorf("attribute list for %q exceeds %d bytes", path, maxAttrs)
	}
	remaining := maxAttrs - n
	b := make([]byte, n)
	n, e = list(path, b)
	if e != nil {
		return nil, e
	}
	if n != len(b) {
		return nil, fmt.Errorf("attribute list changed during capture: %q", path)
	}
	out := map[string][]byte{}
	for name := range strings.SplitSeq(string(b), "\x00") {
		if name == "" {
			continue
		}
		size, e := get(path, name, nil)
		if e != nil {
			return nil, e
		}
		if size < 0 || size > remaining {
			return nil, fmt.Errorf("attributes for %q exceed %d bytes at %q", path, maxAttrs, name)
		}
		remaining -= size
		val := make([]byte, size)
		n, e = get(path, name, val)
		if e != nil {
			return nil, e
		}
		// A zero-length buffer asks for the size again, so growth
		// from an empty value need not return ERANGE.
		if n != size {
			return nil, fmt.Errorf("attribute %q changed during capture: %q", name, path)
		}
		out[name] = val
	}
	return out, nil
}

func fileAttrs(f *os.File) (map[string][]byte, error) {
	fd := int(f.Fd())
	return readAttrs(f.Name(),
		func(_ string, b []byte) (int, error) { return unix.Flistxattr(fd, b) },
		func(_, key string, b []byte) (int, error) { return unix.Fgetxattr(fd, key, b) })
}

// os.Root.FS requires UTF-8 even for directories. WalkDir only needs to
// open directories, so keep its sorted traversal and use rooted Unix opens.
type treeFS struct{ root *os.Root }

func (tree treeFS) Open(name string) (fs.File, error) {
	return tree.root.OpenFile(name, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
}

// Unix names are bytes. Reject noncanonical components and NUL independently
// of character encoding, including for hard-link sources.
func validTreePath(name string) bool {
	return filepath.IsLocal(name) && filepath.Clean(name) == name && !strings.ContainsRune(name, 0)
}

// A trailing slash makes the kernel require a directory during lookup.
// OpenRoot alone opens the final component before checking its type, so a
// FIFO can block indefinitely even if the context is canceled.
func openSourceRoot(path string) (*os.Root, error) {
	if path != "" && !strings.HasSuffix(path, "/") {
		path += "/"
	}
	return os.OpenRoot(path)
}

func Capture(ctx context.Context, v config.Server, sink Sink) error {
	return captureTree(ctx, v, sink, mounts)
}
func captureTree(ctx context.Context, v config.Server, sink Sink, inventory func(string) (map[string]bool, error), private ...os.FileInfo) error {
	return (Access{Server: v, Private: private}).captureTree(ctx, sink, inventory)
}

func (a Access) captureTree(ctx context.Context, sink Sink, inventory func(string) (map[string]bool, error)) error {
	v, private := a.Server, a.Private
	abs, e := filepath.EvalSymlinks(v.Root)
	if e != nil {
		return e
	}
	root, e := openSourceRoot(abs)
	if e != nil {
		return e
	}
	defer root.Close()
	skip, e := inventory(abs)
	if e != nil {
		return e
	}
	boundaries, skipped := mountLayout(abs, v, skip)
	a.reportSkipped(skipped)
	if err := requireMounts(v.Mounts, boundaries); err != nil {
		return err
	}
	hidden := make(map[[2]uint64]bool, len(private))
	for _, info := range private {
		st := info.Sys().(*syscall.Stat_t)
		hidden[[2]uint64{uint64(st.Dev), st.Ino}] = true
	}
	links := map[[2]uint64][]byte{}
	found := map[string]bool{}
	e = fs.WalkDir(treeFS{root}, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		name := "/" + rel
		if rel == "." {
			name = "/"
		}
		path := filepath.Join(abs, rel)
		if skip[path] || !config.Selected(name, v.Include, v.Exclude, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, e := root.Lstat(rel)
		if e != nil {
			return e
		}
		// WalkDir uses the original entry to decide whether to descend.
		if d.Type() != info.Mode().Type() {
			return fmt.Errorf("file type changed during capture: %q", rel)
		}
		st := info.Sys().(*syscall.Stat_t)
		if hidden[[2]uint64{uint64(st.Dev), st.Ino}] {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		explicit := slices.Contains(v.Include, name)
		if info.Mode()&(os.ModeSocket|os.ModeDevice|os.ModeNamedPipe) != 0 {
			if explicit {
				return fmt.Errorf("unsupported file type for include %q: %s", name, info.Mode().Type())
			}
			return nil
		}
		if explicit {
			found[name] = true
		}
		ent := repo.Entry{Path: []byte(rel), Mode: uint32(info.Mode()), UID: int(st.Uid), GID: int(st.Gid), Modified: info.ModTime().UnixNano()}
		if rel == "." {
			// The mount inventory must describe the root we opened.
			current, err := os.Lstat(abs)
			if err != nil {
				return err
			}
			if !os.SameFile(current, info) {
				return errors.New("capture root replaced")
			}
			ent.Mounts = boundaries
		}
		if st.Nlink > 1 && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			k := [2]uint64{uint64(st.Dev), st.Ino}
			if first, ok := links[k]; ok {
				ent.Kind = "hardlink"
				ent.Link = first
				return captureFile(root, rel, info, ent, sink)
			}
			links[k] = ent.Path
		}
		switch {
		case info.IsDir():
			ent.Kind = "dir"
		case info.Mode()&os.ModeSymlink != 0:
			s, e := root.Readlink(rel)
			if e != nil {
				return e
			}
			ent.Link = []byte(s)
			ent.Kind = "symlink"
		case info.Mode().IsRegular():
			ent.Kind = "file"
			ent.Size = info.Size()
		default:
			return fmt.Errorf("unsupported file type: %s", rel)
		}
		return captureFile(root, rel, info, ent, sink)
	})
	if e != nil {
		return e
	}
	after, e := inventory(abs)
	if e != nil {
		return e
	}
	next, nextSkipped := mountLayout(abs, v, after)
	if !sameMounts(boundaries, next) || !sameMounts(skipped, nextSkipped) {
		return errors.New("mount layout changed during capture")
	}
	for _, p := range v.Include {
		if !found[p] {
			return fmt.Errorf("missing include %s", p)
		}
	}
	return nil
}

const (
	accessACL  = "system.posix_acl_access"
	defaultACL = "system.posix_acl_default"
)

// FileMode stores the special permission bits above the Unix mode bits.
func symlinkMode(mode os.FileMode) uint32 {
	bits := uint32(mode.Perm())
	if mode&os.ModeSetuid != 0 {
		bits |= unix.S_ISUID
	}
	if mode&os.ModeSetgid != 0 {
		bits |= unix.S_ISGID
	}
	if mode&os.ModeSticky != 0 {
		bits |= unix.S_ISVTX
	}
	return bits
}

func Restore(ctx context.Context, dest string, each func(Sink) error) error {
	if !filepath.IsAbs(dest) || dest == "/" || filepath.Clean(dest) != dest {
		return errors.New("restore requires a fresh directory with a clean absolute path")
	}
	if e := makeRestoreRoot(dest); e != nil {
		return e
	}
	r, e := os.OpenRoot(dest)
	if e != nil {
		return e
	}
	defer r.Close()
	var stack []repo.Entry
	meta := func(v repo.Entry) error {
		name := string(v.Path)
		// Open beneath the restore root while the new inode is still private.
		// Even a child that fits in PATH_MAX may exceed it under a longer root.
		var f *os.File
		if runtime.GOOS == "darwin" || len(v.Attrs) != 0 {
			var err error
			f, err = openMetadata(r, name, v.Kind == "symlink")
			if err != nil {
				return err
			}
			defer f.Close()
		}
		if e := r.Lchown(name, v.UID, v.GID); e != nil {
			return e
		}
		// Ordinary attributes need write access. Apply them while the new
		// inode is private and writable, before restoring a read-only mode.
		for k, b := range v.Attrs {
			if runtime.GOOS == "linux" && k == accessACL {
				continue
			}
			if e := setFileAttr(f, v.Kind == "symlink", k, b); e != nil {
				return e
			}
		}
		if v.Kind != "symlink" {
			if e := r.Chmod(name, os.FileMode(v.Mode)); e != nil {
				return e
			}
		}
		if v.Kind == "symlink" {
			// Root.Chtimes follows the final link. Resolve only its parent
			// beneath the destination and update the link itself.
			parent, err := r.OpenFile(filepath.Dir(name), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			defer parent.Close()
			if runtime.GOOS == "darwin" {
				mode := symlinkMode(os.FileMode(v.Mode))
				if err := unix.Fchmodat(int(parent.Fd()), filepath.Base(name), mode, unix.AT_SYMLINK_NOFOLLOW); err != nil {
					return fmt.Errorf("restore symlink mode %04o for %q: %w", mode, name, err)
				}
			}
			ts := unix.NsecToTimespec(v.Modified)
			err = unix.UtimesNanoAt(int(parent.Fd()), filepath.Base(name), []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
			if err != nil {
				return err
			}
		} else {
			t := time.Unix(0, v.Modified)
			if err := r.Chtimes(name, t, t); err != nil {
				return err
			}
		}
		if err := restoreACL(f, v); err != nil {
			return fmt.Errorf("restore ACL %q: %w", name, err)
		}
		return nil
	}
	pop := func() error { n := len(stack) - 1; v := stack[n]; stack = stack[:n]; return meta(v) }
	e = each(func(v repo.Entry, rd io.Reader) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		name := string(v.Path)
		if !validTreePath(name) || name == "." && v.Kind != "dir" {
			return repo.ErrCorrupt
		}
		// POSIX group bits can encode an ACL mask rather than the owning
		// group's rights. Reject incompatible ACLs before creating the entry.
		if runtime.GOOS != "linux" {
			_, access := v.Attrs[accessACL]
			_, defaults := v.Attrs[defaultACL]
			if access || defaults {
				return fmt.Errorf("restore %q: POSIX ACL requires a Linux destination", name)
			}
		}
		if runtime.GOOS != "darwin" && len(v.DarwinACL) != 0 {
			return fmt.Errorf("restore %q: macOS ACL requires a macOS destination", name)
		}
		for len(stack) > 0 && !strings.HasPrefix(name, string(stack[len(stack)-1].Path)+"/") && string(stack[len(stack)-1].Path) != "." {
			if e := pop(); e != nil {
				return e
			}
		}
		if name != "." && (len(stack) == 0 || string(stack[len(stack)-1].Path) != filepath.Dir(name)) {
			return repo.ErrCorrupt
		}
		switch v.Kind {
		case "dir":
			if name != "." {
				if e := r.Mkdir(name, 0700); e != nil {
					return e
				}
			}
			stack = append(stack, v)
			return nil
		case "file":
			f, e := r.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				return e
			}
			if e = writeFile(f, rd, v.Size); e != nil {
				f.Close()
				return e
			}
			if e = f.Close(); e != nil {
				return e
			}
		case "symlink":
			// Ordinary Linux symlinks always have mode 0777.
			if mode := symlinkMode(os.FileMode(v.Mode)); runtime.GOOS == "linux" && mode != 0777 {
				return fmt.Errorf("cannot restore symlink mode %04o for %q on Linux", mode, name)
			}
			// Root can resolve an in-tree alias. Require the actual parent
			// directory before creating a link or applying its metadata.
			parent, err := r.Lstat(filepath.Dir(name))
			if err != nil {
				return err
			}
			if !parent.IsDir() {
				return fmt.Errorf("restore parent changed for %q", name)
			}
			if e := r.Symlink(string(v.Link), name); e != nil {
				return e
			}
		case "hardlink":
			src := string(v.Link)
			if !validTreePath(src) {
				return repo.ErrCorrupt
			}
			info, e := r.Lstat(src)
			kind := os.FileMode(v.Mode).Type()
			if e != nil || (kind != 0 && kind != os.ModeSymlink) || info.Mode().Type() != kind {
				return repo.ErrCorrupt
			}
			// Root.Link uses linkat without following the final symlink.
			return r.Link(src, name)
		default:
			return repo.ErrCorrupt
		}
		return meta(v)
	})
	if e != nil {
		return e
	}
	for len(stack) > 0 {
		if e := pop(); e != nil {
			return e
		}
	}
	return nil
}

type sparseFile interface {
	io.WriterAt
	Truncate(int64) error
}

func writeFile(f sparseFile, r io.Reader, size int64) error {
	const block = 4096
	var buf [32768]byte
	var zeros [block]byte
	for offset := int64(0); offset < size; {
		b := buf[:min(size-offset, int64(len(buf)))]
		if _, e := io.ReadFull(r, b); e != nil {
			return e
		}
		// Skip zero blocks within a buffer, but coalesce adjacent data
		// blocks so that dense files still use one write per buffer.
		start := 0
		for i := 0; i < len(b); i += block {
			end := min(i+block, len(b))
			if !bytes.Equal(b[i:end], zeros[:end-i]) {
				continue
			}
			if start < i {
				if _, e := f.WriteAt(b[start:i], offset+int64(start)); e != nil {
					return e
				}
			}
			start = end
		}
		if start < len(b) {
			if _, e := f.WriteAt(b[start:], offset+int64(start)); e != nil {
				return e
			}
		}
		offset += int64(len(b))
	}
	return f.Truncate(size)
}

func openMetadata(root *os.Root, rel string, link bool) (*os.File, error) {
	if link {
		return openSymlink(root, rel)
	}
	return root.OpenFile(rel, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

// A file can be renamed or removed between traversal and open.
func captureFile(root *os.Root, rel string, info os.FileInfo, ent repo.Entry, sink Sink) error {
	f, e := openMetadata(root, rel, info.Mode()&os.ModeSymlink != 0)
	if e != nil {
		return e
	}
	defer f.Close()
	before, e := f.Stat()
	if e != nil {
		return e
	}
	if !os.SameFile(before, info) {
		return errors.New("source replaced")
	}
	// Read attributes from the same inode even if an ancestor is renamed.
	if e = captureMetadata(f, &ent); e != nil {
		return fmt.Errorf("read metadata %q: %w", rel, e)
	}
	if ent.Kind != "file" {
		return sink(ent, nil)
	}
	if e = sink(ent, f); e != nil {
		return e
	}
	after, e := f.Stat()
	if e != nil {
		return e
	}
	// Writers can restore the original size and mtime after an in-place rewrite.
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) ||
		changeTime(after.Sys().(*syscall.Stat_t)) != changeTime(info.Sys().(*syscall.Stat_t)) {
		return fmt.Errorf("file changed during capture: %s", rel)
	}
	return nil
}
