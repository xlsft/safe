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

func TestMountinfoUnicodeSpace(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	const mirror = "data\u00a0mirror"
	for _, dir := range []string{"data", mirror} {
		ok(t, os.Mkdir(root+"/"+dir, 0700))
		ok(t, os.WriteFile(root+"/"+dir+"/item", nil, 0600))
	}
	table := t.TempDir() + "/mountinfo"
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	mount := func(t *testing.T, kind string) {
		line := fmt.Sprintf("1 0 1:2 / %s/%s rw - %s dev rw\n", root, mirror, kind)
		ok(t, os.WriteFile(table, []byte(line), 0600))
	}
	t.Run("required", func(t *testing.T) {
		mount(t, "ext4")
		v := config.Server{Root: root, Mounts: []string{"/data"}}
		if err := captureTree(t.Context(), v, discard, inventory); err == nil ||
			!strings.Contains(err.Error(), "missing required mount") {
			t.Fatalf("neighboring mount satisfied /data: %v", err)
		}
		v.Mounts = []string{"/" + mirror}
		ok(t, captureTree(t.Context(), v, discard, inventory))
	})
	t.Run("skipped", func(t *testing.T) {
		mount(t, "tmpfs")
		var paths []string
		err := captureTree(t.Context(), config.Server{Root: root}, func(e repo.Entry, r io.Reader) error {
			paths = append(paths, string(e.Path))
			return discard(e, r)
		}, inventory)
		ok(t, err)
		if !slices.Equal(paths, []string{".", "data", "data/item"}) {
			t.Fatalf("captured %q", paths)
		}
	})
}
