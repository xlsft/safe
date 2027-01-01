package secret

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestInitWithEntriesRejectsInvalidBatch(t *testing.T) {
	dir := t.TempDir()
	chain := Chain{File: dir + "/keychain.age", Key: dir + "/private/safe.agekey"}
	for _, entries := range []map[string][]byte{
		{"ok": {1}, "": {2}},
		{"ok": {1}, "empty": nil},
		{"oversize": make([]byte, 13<<20)},
	} {
		reject(t, chain.InitWithEntries(t.Context(), entries))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, entries := range []map[string][]byte{{"ok": {1}}, {}} {
		if err := chain.InitWithEntries(ctx, entries); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected canceled initialization, got %v", err)
		}
	}
	files, err := os.ReadDir(dir)
	check(t, err)
	if len(files) != 0 {
		t.Fatal("unsuccessful initialization left files behind")
	}
}
