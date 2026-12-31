package server

import (
	"os"
	"runtime"
	"strings"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
)

func TestRestoreRejectsForeignACLBeforeCreatingEntry(t *testing.T) {
	for _, key := range []string{"system.posix_acl_access", "system.posix_acl_default", "DarwinACL"} {
		if key == "DarwinACL" && runtime.GOOS == "darwin" || key != "DarwinACL" && runtime.GOOS == "linux" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			dest := t.TempDir() + "/restore"
			v := repo.Entry{Path: []byte("private"), Kind: "file", UID: os.Getuid(), GID: os.Getgid(), Mode: 0640}
			if key == "DarwinACL" {
				v.DarwinACL = make([]byte, 8)
			} else {
				// The group read bit is the mask. The owning group has no access.
				v.Attrs = repo.Attributes{key: {
					2, 0, 0, 0,
					1, 0, 6, 0, 255, 255, 255, 255,
					2, 0, 4, 0, 233, 3, 0, 0,
					4, 0, 0, 0, 255, 255, 255, 255,
					16, 0, 4, 0, 255, 255, 255, 255,
					32, 0, 0, 0, 255, 255, 255, 255,
				}}
				if key == "system.posix_acl_default" {
					v.Kind = "dir"
				}
			}
			err := Restore(t.Context(), dest, func(s Sink) error {
				if err := s(repo.Entry{Path: []byte("."), Kind: "dir", UID: os.Getuid(), GID: os.Getgid(), Mode: 0700}, nil); err != nil {
					return err
				}
				return s(v, nil)
			})
			if err == nil || !strings.Contains(err.Error(), "ACL") || !strings.Contains(err.Error(), "private") {
				t.Fatalf("expected ACL error for private, got %v", err)
			}
			if _, err := os.Lstat(dest + "/private"); !os.IsNotExist(err) {
				t.Fatalf("unsupported ACL left a restored entry: %v", err)
			}
		})
	}
}
