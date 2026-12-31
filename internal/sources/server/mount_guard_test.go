package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestVolumeDisappearsDuringWalk(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	ok(t, e)
	table := t.TempDir() + "/mountinfo"
	ok(t, os.Mkdir(root+"/vol", 0700))
	ok(t, os.WriteFile(table, []byte(fmt.Sprintf("1 0 1:1 / %s/vol rw - ext4 dev rw\n", root)), 0600))
	inventory := func(path string) (map[string]bool, error) { return loadMounts(path, table) }
	err := captureTree(context.Background(), config.Server{Root: root, Include: []string{"/vol"}}, func(e repo.Entry, _ io.Reader) error {
		if string(e.Path) == "." {
			return os.WriteFile(table, []byte("1 0 1:2 / / rw - ext4 dev rw\n"), 0600)
		}
		return nil
	}, inventory)
	bad(t, err)
}

func TestMountSelectionAndRemoteCapture(t *testing.T) {
	v := config.Server{Exclude: []string{"/private"}}
	paths := mountPaths("/disk/root", v, map[string]bool{"/disk": false, "/disk/root": false, "/disk/root/vol": false, "/disk/root/private": false, "/disk/root/skip": true, "/disk/root/skip/data": false})
	if !sameMounts(paths, [][]byte{[]byte(".."), []byte("/"), []byte("/vol")}) {
		t.Fatalf("mounts: %q", paths)
	}
	read := func(kind string, names [][]byte) error {
		var buf bytes.Buffer
		buf.WriteString("SAFE1")
		if kind != "" {
			ok(t, WriteEntry(&buf, repo.Entry{Path: []byte("."), Kind: kind, Mounts: names}, nil))
		}
		ok(t, binary.Write(&buf, binary.BigEndian, uint32(0)))
		return receiveTree(&buf, []string{"/vol"}, func(repo.Entry, io.Reader) error { return nil })
	}
	ok(t, read("dir", paths))
	bad(t, read("dir", nil))
	bad(t, read("file", nil))
	bad(t, read("", nil))
	bad(t, captureTree(t.Context(), config.Server{Root: t.TempDir(), Mounts: []string{"/vol"}}, nil, func(string) (map[string]bool, error) { return nil, nil }))
}

func TestFailWhenFinalMountInventoryIsUnreadable(t *testing.T) {
	calls := 0
	entries := 0
	err := captureTree(t.Context(), config.Server{Root: t.TempDir()}, func(repo.Entry, io.Reader) error { entries++; return nil }, func(string) (map[string]bool, error) {
		calls++
		if calls == 1 {
			return map[string]bool{}, nil
		}
		return nil, os.ErrPermission
	})
	if err != os.ErrPermission || calls != 2 || entries != 1 {
		t.Fatalf("calls=%d entries=%d err=%v", calls, entries, err)
	}
}

func TestRequiredMountInventory(t *testing.T) {
	path := t.TempDir() + "/mountinfo"
	if _, err := mountInventory("/", path, true); !os.IsNotExist(err) {
		t.Fatalf("missing mountinfo: %v", err)
	}
	for _, line := range []string{"", "1 0 1:1 / nonabsolute rw - ext4 dev rw\n", "1 0 1:1 / /data/../vol rw - ext4 dev rw\n"} {
		ok(t, os.WriteFile(path, []byte(line), 0600))
		_, err := mountInventory("/", path, true)
		bad(t, err)
	}
}
