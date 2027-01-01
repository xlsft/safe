package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

type mountPoint struct {
	id   string
	skip bool
}

// Resolve each path through its nearest visible ancestor. A mount over
// /srv can hide /srv/data while both rows remain in mountinfo. Stacks
// at the same path also use parent IDs, independent of row order.
func visibleMounts(root string, stacks map[string]map[string]mountPoint, ids map[string]bool) map[string]bool {
	visible := make(map[string]string)
	out := make(map[string]bool)
	for _, path := range slices.Sorted(maps.Keys(stacks)) {
		stack := stacks[path]
		var parent string
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			parent = visible[dir]
			if parent != "" || dir == "/" {
				break
			}
		}
		if parent == "" {
			// A parent outside the reader's root has no mountinfo row.
			for id, point := range stack {
				if !ids[id] || id == point.id {
					parent = id
					break
				}
			}
		}
		for {
			point, ok := stack[parent]
			if !ok {
				break
			}
			delete(stack, parent)
			visible[path], out[path] = point.id, point.skip
			parent = point.id
		}
	}
	// Keep the namespace root for lookups only when capturing a subtree.
	if root != "/" {
		delete(out, "/")
	}
	return out
}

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

// Only the SSH root frame may carry the optional diagnostic. Keep the
// list bounded and quote raw Unix names before logging to the operator.
type mountReport struct {
	Count int
	Paths string
}

func (a Access) reportSkipped(skipped [][]byte) {
	if len(skipped) == 0 {
		return
	}
	report := mountReport{len(skipped), fmt.Sprintf("%.256q", skipped[:min(len(skipped), 16)])}
	if a.report != nil {
		*a.report = report
		return
	}
	report.log(a.Source)
}

func (r mountReport) log(source string) {
	if r.Count > 0 && len(r.Paths) <= 32<<10 {
		slog.Info("skipped mounts", "source", source, "count", r.Count, "paths", r.Paths)
	}
}

func receiveTree(r io.Reader, want []string, sink Sink) error {
	return (Access{Server: config.Server{Mounts: want}}).receiveTree(r, sink)
}

func (a Access) receiveTree(r io.Reader, sink Sink) error {
	want := a.Server.Mounts
	first := true
	err := receiveStream(r, false, a.Source, func(e repo.Entry, rd io.Reader) error {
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
