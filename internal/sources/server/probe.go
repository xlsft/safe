package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

// ProbeLocal checks a resolved root, mount inventory and explicit selections
// without walking subtrees, reading file contents or running hooks.
func (a Access) ProbeLocal(ctx context.Context) error {
	return a.probeLocal(ctx, mounts)
}

func (a Access) probeLocal(ctx context.Context, inventory func(string) (map[string]bool, error)) error {
	v := a.Server
	root, err := openSourceRoot(v.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	skip, err := inventory(v.Root)
	if err != nil {
		return err
	}
	names, skipped := mountLayout(v.Root, v, skip)
	a.reportSkipped(skipped)
	if err := requireMounts(v.Mounts, names); err != nil {
		return err
	}
	for _, name := range append([]string{"/"}, v.Include...) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !config.Selected(name, v.Include, v.Exclude, true) {
			return fmt.Errorf("excluded include %q", name)
		}
		// The capture walker records symlinks but never descends through one.
		rel := "."
		for part := range strings.SplitSeq(strings.TrimPrefix(name, "/"), "/") {
			rel = filepath.Join(rel, part)
			if skip[filepath.Join(v.Root, rel)] {
				return fmt.Errorf("unselected mount in include %q", name)
			}
			info, err := root.Lstat(rel)
			if err != nil {
				return fmt.Errorf("missing include %q: %w", name, err)
			}
			if slices.ContainsFunc(a.Private, func(p os.FileInfo) bool { return os.SameFile(p, info) }) {
				return fmt.Errorf("private include %q", name)
			}
			if info.Mode()&os.ModeSymlink != 0 && rel == strings.TrimPrefix(name, "/") {
				continue
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("unsupported file type for include %q", name)
			}
			f, err := root.OpenFile(rel, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			f.Close()
		}
	}
	return nil
}
