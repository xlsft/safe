package server

import (
	"os"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestRestoreMetadataFailures(t *testing.T) {
	dir := repo.Entry{Kind: "dir", Path: []byte("."), Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}
	child := dir
	child.Path = []byte("child")
	child.Attrs = repo.Attributes{"user.note": []byte("value")}

	dest := t.TempDir() + "/restore"
	err := Restore(t.Context(), dest, func(s Sink) error {
		ok(t, s(dir, nil))
		ok(t, s(child, nil))
		return os.Remove(dest + "/child")
	})
	if !os.IsNotExist(err) {
		t.Fatalf("missing attribute target: %v", err)
	}

	// Linux does not permit user attributes on symlinks. The descriptor must
	// identify the link itself even when its target accepts those attributes.
	target := t.TempDir() + "/target"
	ok(t, os.WriteFile(target, nil, 0600))
	child.Kind, child.Link, child.Mode = "symlink", []byte(target), uint32(os.ModeSymlink|0777)
	bad(t, Restore(t.Context(), t.TempDir()+"/links", func(s Sink) error {
		ok(t, s(dir, nil))
		return s(child, nil)
	}))
	got, err := attrs(target)
	ok(t, err)
	if _, ok := got["user.note"]; ok {
		t.Fatal("attribute applied to symlink target")
	}

	dir.Attrs = repo.Attributes{accessACL: {1}}
	bad(t, Restore(t.Context(), t.TempDir()+"/acl", func(s Sink) error { return s(dir, nil) }))
}
