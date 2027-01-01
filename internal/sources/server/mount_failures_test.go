package server

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestMountProbeFailures(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	ok(t, os.MkdirAll(root+"/srv/data", 0700))
	ok(t, os.WriteFile(root+"/srv/key", nil, 0600))
	key, err := os.Stat(root + "/srv/key")
	ok(t, err)
	table := t.TempDir() + "/mountinfo"
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	a := Access{Source: "web", Server: config.Server{Local: true, Root: root, Mounts: []string{"/srv/data"}}}
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	if err := a.probeLocal(t.Context(), inventory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreadable inventory: %v", err)
	}
	// Even when the directory exists, the visible parent shadows both
	// the required volume and an unrelated NFS mount in the old tree.
	write := func(parent int) {
		rows := fmt.Sprintf(`1 0 8:1 / / rw - ext4 dev rw
2 1 8:2 / %[1]s/srv rw - xfs dev rw
3 %[2]d 8:3 / %[1]s/srv/data rw - ext4 dev rw
4 1 0:4 / %[1]s/srv/old rw - nfs host:/share rw
`, strings.ReplaceAll(root, " ", `\040`), parent)
		ok(t, os.WriteFile(table, []byte(rows), 0600))
	}
	write(1)
	if err := a.probeLocal(t.Context(), inventory); err == nil || !strings.Contains(err.Error(), "missing required mount") {
		t.Fatalf("hidden mount: %v", err)
	}
	write(2)
	a.Private = []os.FileInfo{key}
	a.Server.Include = []string{"/srv"}
	ok(t, a.probeLocal(t.Context(), inventory))
	a.Server.Include = []string{"/srv", "/srv/missing"}
	if err := a.probeLocal(t.Context(), inventory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing include: %v", err)
	}
	a.Server.Include = []string{"/srv", "/srv/key"}
	if err := a.probeLocal(t.Context(), inventory); err == nil || !strings.Contains(err.Error(), "private include") {
		t.Fatalf("private include: %v", err)
	}
	if log.Len() != 0 {
		t.Fatalf("reported a hidden mount: %s", &log)
	}
}

func TestMountReportFrameFailure(t *testing.T) {
	var wire bytes.Buffer
	report := &mountReport{Count: 1, Paths: `["/remote"]`}
	entry := repo.Entry{Path: []byte("."), Kind: "dir", Headers: repo.HeaderValues{"invalid\nname": "value"}}
	// A diagnostic must not mask metadata encoding errors or emit a partial frame.
	if err := writeFrame(&wire, entry, nil, report); err == nil || wire.Len() != 0 {
		t.Fatalf("invalid frame wrote %d bytes, err=%v", wire.Len(), err)
	}
}
