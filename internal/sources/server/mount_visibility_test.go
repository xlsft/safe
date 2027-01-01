package server

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestFilesHiddenMount(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	ok(t, os.Mkdir(root+"/srv", 0700))
	ok(t, os.WriteFile(root+"/srv/readme", nil, 0600))
	table := t.TempDir() + "/mountinfo"
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	write := func(parent int) {
		rows := fmt.Sprintf(`30 1 8:1 / / rw - ext4 dev rw
31 %[2]d 8:2 / %[1]s/srv/data rw - ext4 dev rw
32 30 8:3 / %[1]s/srv rw - ext4 dev rw
`, strings.ReplaceAll(root, " ", `\040`), parent)
		ok(t, os.WriteFile(table, []byte(rows), 0600))
	}
	// The newer mount at /srv hides the older /srv/data on the same parent.
	write(30)
	v := config.Server{Local: true, Root: root, Mounts: []string{"/srv/data"}}
	for _, dir := range []string{"", "/srv/data"} {
		if dir != "" {
			ok(t, os.Mkdir(root+dir, 0700))
		}
		err := captureTree(t.Context(), v, discard, inventory)
		if err == nil || !strings.Contains(err.Error(), "missing required mount") {
			t.Errorf("hidden volume with directory %q accepted: %v", dir, err)
		}
	}
	// The baseline must also see the loss when mounts is omitted.
	var paths []string
	var seen [][]byte
	ok(t, captureTree(t.Context(), config.Server{Root: root}, func(e repo.Entry, r io.Reader) error {
		paths = append(paths, string(e.Path))
		seen = append(seen, e.Mounts...)
		return discard(e, r)
	}, inventory))
	if !sameMounts(seen, [][]byte{[]byte("/srv")}) ||
		!slices.Equal(paths, []string{".", "srv", "srv/data", "srv/readme"}) {
		t.Errorf("inventory=%q captured=%q", seen, paths)
	}
	write(32)
	ok(t, captureTree(t.Context(), v, discard, inventory))
}

func TestFilesVisibleMountStack(t *testing.T) {
	table := t.TempDir() + "/mountinfo"
	// Rows may arrive out of order. Only the upper mount at /srv and
	// children attached to it are reachable, including from a subdirectory.
	const rows = `5 4 8:5 / /srv/tree/live rw - ext4 dev rw
4 2 8:4 / /srv rw - ext4 dev rw
6 3 8:6 / /srv/tree/lost/data rw - ext4 dev rw
3 2 8:3 / /srv/tree/lost rw - ext4 dev rw
2 1 8:2 / /srv rw - tmpfs tmp rw
1 0 8:1 / / rw - ext4 dev rw
`
	ok(t, os.WriteFile(table, []byte(rows), 0600))
	for root, count := range map[string]int{"/": 3, "/srv/tree": 2} {
		got, err := loadMounts(root, table)
		ok(t, err)
		for _, name := range []string{"/srv", "/srv/tree/live"} {
			if skip, exists := got[name]; !exists || skip {
				t.Errorf("missing visible %q in %v", name, got)
			}
		}
		_, hasRoot := got["/"]
		if hasRoot != (root == "/") || len(got) != count {
			t.Errorf("unexpected inventory at %q: %v", root, got)
		}
	}
}
