package server

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestSkippedMountChangeDuringCapture(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	ok(t, os.Mkdir(root+"/volume", 0700))
	ok(t, os.WriteFile(root+"/volume/temp", nil, 0600))
	table := t.TempDir() + "/mountinfo"
	base := "1 0 1:1 / / rw - ext4 dev rw\n"
	mounted := base + fmt.Sprintf("2 1 1:2 / %s/volume rw - tmpfs tmp rw\n", root)
	for _, tc := range []struct {
		name, before, after string
		exclude             []string
		wantErr             bool
	}{
		{"appears", base, mounted, nil, true},
		{"disappears", mounted, base, nil, true},
		{"stable", mounted, mounted, nil, false},
		{"excluded", base, mounted, []string{"/volume"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok(t, os.WriteFile(table, []byte(tc.before), 0600))
			cfg := config.Server{Root: root, Exclude: tc.exclude}
			inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
			err := captureTree(t.Context(), cfg, func(e repo.Entry, r io.Reader) error {
				if string(e.Path) == "." {
					if len(e.Mounts) != 0 {
						t.Fatalf("skipped mount in manifest: %q", e.Mounts)
					}
					return os.WriteFile(table, []byte(tc.after), 0600)
				}
				return discard(e, r)
			}, inventory)
			if !tc.wantErr {
				ok(t, err)
			} else if err == nil || !strings.Contains(err.Error(), "mount layout changed") {
				t.Fatalf("expected mount layout error, got %v", err)
			}
		})
	}
}
