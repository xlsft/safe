package server

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestRestoreDeepDarwinMetadata(t *testing.T) {
	base := t.TempDir()
	src := base + "/s"
	dest := base + "/" + strings.Repeat("d", 210)
	// Capture paths fit in PATH_MAX. Restoring the same tree adds over 200 bytes.
	part := strings.Repeat("a", 160) + "/"
	dir := strings.Repeat(part, (unix.PathMax-len(src)-20)/len(part)) + "subdir"
	if len(dest+"/"+dir) < unix.PathMax {
		t.Fatal("fixture does not exceed PATH_MAX")
	}
	ok(t, os.MkdirAll(src+"/"+dir, 0700))
	ok(t, os.WriteFile(src+"/"+dir+"/file", []byte("data"), 0600))
	ok(t, os.Symlink("missing", src+"/"+dir+"/link"))
	ok(t, exec.Command("/bin/chmod", "+a", "everyone allow read", src+"/"+dir+"/file").Run())
	for _, suffix := range []string{"", "/file", "/link"} {
		ok(t, unix.Lsetxattr(src+"/"+dir+suffix, "user.note", []byte("deep"+suffix), 0))
	}
	req, err := json.Marshal(request{Version: 1, Root: src})
	ok(t, err)
	var stream bytes.Buffer
	ok(t, Read(t.Context(), bytes.NewReader(req), &stream))
	ok(t, Restore(t.Context(), dest, func(s Sink) error { return receive(&stream, s) }))

	root, err := os.OpenRoot(dest)
	ok(t, err)
	defer root.Close()
	data, err := root.ReadFile(dir + "/file")
	ok(t, err)
	if string(data) != "data" {
		t.Fatalf("restored data = %q", data)
	}
	for _, suffix := range []string{"", "/file", "/link"} {
		f, err := openMetadata(root, dir+suffix, suffix == "/link")
		ok(t, err)
		var entry repo.Entry
		ok(t, captureMetadata(f, &entry))
		ok(t, f.Close())
		want, err := readDarwinACL(src + "/" + dir + suffix)
		ok(t, err)
		if !bytes.Equal(entry.DarwinACL, want) || string(entry.Attrs["user.note"]) != "deep"+suffix {
			t.Errorf("wrong ACL or xattr on %q", suffix)
		}
	}
}
