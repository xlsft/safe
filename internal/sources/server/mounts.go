package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

// A true table entry is pruned by the walker. False entries identify
// mounted filesystems selected for capture, including the backing mount
// when the source is a subdirectory on a separate disk.
func mountPaths(root string, v config.Server, table map[string]bool) [][]byte {
	names, _ := mountLayout(root, v, table)
	return names
}

// Skipped boundaries affect the walk but must never enter the manifest.
func mountLayout(root string, v config.Server, table map[string]bool) (names, skipped [][]byte) {
	for p, skip := range table {
		if p != root && config.Inside(root, p) {
			// Record only the depth of a covering mount, never an absolute host path.
			up, _ := filepath.Rel(root, p)
			names = append(names, []byte(up))
			continue
		}
		name := "/" + strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
		if !config.Selected(name, v.Include, v.Exclude, true) {
			continue
		}
		masked := false
		for dir := filepath.Dir(p); dir != root && dir != "/" && p != root; dir = filepath.Dir(dir) {
			if table[dir] {
				masked = true
				break
			}
		}
		if masked {
			continue
		}
		if skip {
			skipped = append(skipped, []byte(name))
		} else {
			names = append(names, []byte(name))
		}
	}
	slices.SortFunc(names, bytes.Compare)
	slices.SortFunc(skipped, bytes.Compare)
	return names, skipped
}

func sameMounts(old, next [][]byte) bool { return slices.EqualFunc(old, next, bytes.Equal) }

func requireMounts(want []string, actual [][]byte) error {
	for _, name := range want {
		if !slices.ContainsFunc(actual, func(n []byte) bool { return string(n) == name }) {
			return fmt.Errorf("missing required mount %q", name)
		}
	}
	return nil
}

func receiveTree(r io.Reader, want []string, sink Sink) error {
	first := true
	err := receive(r, func(e repo.Entry, rd io.Reader) error {
		if first && len(want) > 0 {
			if e.Kind != "dir" || string(e.Path) != "." {
				return errors.New("missing mount inventory")
			}
			if err := requireMounts(want, e.Mounts); err != nil {
				return err
			}
		}
		first = false
		return sink(e, rd)
	})
	if err == nil && first && len(want) > 0 {
		return errors.New("empty mount inventory")
	}
	return err
}
