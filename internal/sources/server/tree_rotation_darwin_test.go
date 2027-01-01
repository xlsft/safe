package server

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"golang.org/x/sys/unix"
)

func TestDarwinMetadataAfterReplacement(t *testing.T) {
	path := t.TempDir() + "/file"
	ok(t, os.WriteFile(path, nil, 0600))
	ok(t, exec.Command("/bin/chmod", "+a", "everyone allow read", path).Run())
	want, err := readDarwinACL(path)
	ok(t, err)
	ok(t, unix.Lsetxattr(path, "com.apple.ResourceFork", []byte("original"), 0))
	f, err := os.Open(path)
	ok(t, err)
	defer f.Close()
	ok(t, os.Rename(path, path+".old"))
	ok(t, os.WriteFile(path, nil, 0600))
	var entry repo.Entry
	ok(t, captureMetadata(f, &entry))
	if len(want) == 0 || !bytes.Equal(entry.DarwinACL, want) ||
		string(entry.Attrs["com.apple.ResourceFork"]) != "original" {
		t.Fatal("lost ACL or resource fork from the original file")
	}
}
