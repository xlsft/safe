package server

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestFilesSkippedMount(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	ok(t, err)
	ok(t, os.Mkdir(root+"/remote", 0700))
	ok(t, os.WriteFile(root+"/remote/item", nil, 0600))
	ok(t, os.WriteFile(root+"/readme", nil, 0600))
	table := t.TempDir() + "/mountinfo"
	rows := fmt.Sprintf(`30 1 8:1 / / rw - ext4 dev rw
31 30 0:40 / %[1]s/remote rw - nfs host:/share rw
32 31 0:41 / %[1]s/remote/secret rw - tmpfs tmp rw
33 30 0:42 / %[1]s/excluded rw - tmpfs tmp rw
`, strings.ReplaceAll(root, " ", `\040`))
	ok(t, os.WriteFile(table, []byte(rows), 0600))
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	v := config.Server{Local: true, Root: root, Exclude: []string{"/excluded"}}
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	var paths []string
	sink := func(e repo.Entry, r io.Reader) error {
		paths = append(paths, string(e.Path))
		if len(e.Mounts) != 0 {
			t.Errorf("unexpected manifest mounts %q", e.Mounts)
		}
		return discard(e, r)
	}
	a := Access{Server: v, Source: "web"}
	check := func() {
		t.Helper()
		var report struct {
			Source string
			Count  int
			Paths  string
		}
		ok(t, json.Unmarshal(log.Bytes(), &report))
		if report.Source != "web" || report.Count != 1 || report.Paths != `["/remote"]` || strings.Contains(log.String(), root) {
			t.Fatalf("unexpected report %s", &log)
		}
		log.Reset()
	}
	ok(t, a.probeLocal(t.Context(), inventory))
	check()
	ok(t, a.captureTree(t.Context(), sink, inventory))
	check()
	if !slices.Equal(paths, []string{".", "readme"}) {
		t.Fatalf("captured %q", paths)
	}

	// The remote reader sends one optional diagnostic in the root frame.
	// A legacy reader of that frame can still decode the original entry.
	raw, err := json.Marshal(request{Version: 1, Root: root, Exclude: v.Exclude})
	ok(t, err)
	var wire bytes.Buffer
	ok(t, readTree(t.Context(), bytes.NewReader(raw), &wire, inventory))
	b := wire.Bytes()
	var rootEntry repo.Entry
	ok(t, json.Unmarshal(b[9:9+binary.BigEndian.Uint32(b[5:9])], &rootEntry))
	if string(rootEntry.Path) != "." || len(rootEntry.Mounts) != 0 || log.Len() != 0 {
		t.Fatalf("unexpected SSH root %v or log %s", rootEntry, &log)
	}
	paths = nil
	ok(t, a.receiveTree(&wire, sink))
	check()
	if !slices.Equal(paths, []string{".", "readme"}) {
		t.Fatalf("SSH captured %q", paths)
	}
	a.Server.Exclude = append(a.Server.Exclude, "/remote")
	ok(t, a.probeLocal(t.Context(), inventory))
	ok(t, a.captureTree(t.Context(), discard, inventory))
	if log.Len() != 0 {
		t.Fatalf("reported an excluded mount: %s", &log)
	}
}

func TestFilesMountReportBounds(t *testing.T) {
	var report mountReport
	a := Access{report: &report}
	skipped := make([][]byte, 17)
	skipped[0] = []byte("/weird\n\xff")
	skipped[1] = []byte(strings.Repeat("z", 300))
	skipped[16] = []byte("/omitted")
	a.reportSkipped(skipped)
	if report.Count != len(skipped) || !strings.Contains(report.Paths, `/weird\n\xff`) ||
		strings.Contains(report.Paths, "omitted") || strings.Count(report.Paths, "z") != 256 {
		t.Fatalf("bad summary: %+v", report)
	}

	// A diagnostic cannot displace entry metadata at the SAFE1 frame limit.
	v := repo.Entry{Path: []byte("."), Kind: "dir"}
	raw, err := json.Marshal(v)
	ok(t, err)
	v.Link = make([]byte, (repo.MaxEntryMetadata-len(raw)-16)/4*3)
	var wire bytes.Buffer
	ok(t, writeFrame(&wire, v, nil, &report))
	if bytes.Contains(wire.Bytes(), []byte("SkippedMounts")) || wire.Len() > repo.MaxEntryMetadata+4 {
		t.Fatal("report exceeded metadata limit")
	}
}
