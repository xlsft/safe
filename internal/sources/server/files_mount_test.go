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

func TestFilesLocalMount(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	for _, name := range []string{"data", "bind", "proc", "temp", "remote", "overlay"} {
		ok(t, os.Mkdir(root+"/"+name, 0700))
	}
	ok(t, os.WriteFile(root+"/data/item", []byte("archive"), 0600))
	ok(t, os.WriteFile(root+"/other", nil, 0600))

	table := t.TempDir() + "/mountinfo"
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	for _, fsType := range []string{"ext4", "ntfs3", "jfs"} {
		t.Run(fsType, func(t *testing.T) {
			rows := fmt.Sprintf(`1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / %[1]s/data rw - %[2]s /dev/sda2 rw
3 1 8:2 /sub %[1]s/bind rw - %[2]s /dev/sda2 rw
4 1 0:3 / %[1]s/proc rw - proc proc rw
5 1 0:4 / %[1]s/temp rw - tmpfs tmpfs rw
6 1 0:5 / %[1]s/remote rw - nfs host:/share rw
7 1 0:6 / %[1]s/overlay rw - overlay overlay rw
`, strings.ReplaceAll(root, " ", `\040`), fsType)
			ok(t, os.WriteFile(table, []byte(rows), 0600))

			// A first capture has no previous inventory or required mounts.
			var paths []string
			ok(t, captureTree(t.Context(), config.Server{Root: root}, func(e repo.Entry, r io.Reader) error {
				paths = append(paths, string(e.Path))
				if string(e.Path) == "." && !sameMounts(e.Mounts, [][]byte{[]byte("/data")}) {
					t.Errorf("mounts = %q, want only /data", e.Mounts)
				}
				return discard(e, r)
			}, inventory))
			if !slices.Equal(paths, []string{".", "data", "data/item", "other"}) {
				t.Fatalf("captured paths = %q", paths)
			}

			v := config.Server{Root: root, Mounts: []string{"/data"}}
			ok(t, captureTree(t.Context(), v, discard, inventory))
			v.Mounts = []string{"/bind"}
			bad(t, captureTree(t.Context(), v, discard, inventory))
		})
	}
}
