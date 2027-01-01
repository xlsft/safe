package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncludeGlobDirectoryErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inventory [daily]")
	group := filepath.Join(dir, "groups", "web")
	if err := os.MkdirAll(group, 0700); err != nil {
		t.Fatal(err)
	}
	plan, err := os.ReadFile("../safe.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(group, "part.yaml"), plan, 0600); err != nil {
		t.Fatal(err)
	}
	// Intermediate wildcards can also match files. They need no read access.
	if err := os.WriteFile(filepath.Join(dir, "groups", "doc"), nil, 0000); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "safe.yaml")
	if err := os.WriteFile(file, []byte("include: ['./groups/[dw]*/part.y?ml']"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(file); err != nil {
		t.Fatal(err)
	}
	// A symlink loop also forces a lookup error when tests run as root.
	if err := os.Symlink("db", filepath.Join(dir, "groups", "db")); err != nil {
		t.Fatal(err)
	}
	if c, err := LoadRecovery(file); err == nil || c != nil || !strings.Contains(err.Error(), "groups/db") {
		t.Fatalf("expected lookup error for groups/db, got %v", err)
	}
}

func TestMissingGlobDirectoryDiagnostic(t *testing.T) {
	file := filepath.Join(t.TempDir(), "safe.yaml")
	if err := os.WriteFile(file, []byte("include: ['absent/*.yaml']"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(file); err == nil || !strings.Contains(err.Error(), "unmatched include absent/*.yaml") {
		t.Fatalf("missing include diagnostic: %v", err)
	}
}
