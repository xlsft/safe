package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryDestinationAliases(t *testing.T) {
	f := newArchive(t)
	key, err := f.ExportRecovery(t.Context())
	must(t, err)
	digest := strings.TrimSuffix(filepath.Base(key), ".age")
	must(t, os.WriteFile(f.dir+"/key", []byte(f.offline.String()), 0600))
	base := t.TempDir()
	must(t, os.MkdirAll(base+"/disk/current", 0700))
	must(t, os.Symlink("disk/current", base+"/current"))

	for _, suffix := range []string{"/current/../rescue", "/disk/./rescue", "/disk//rescue", "/disk/rescue/"} {
		if err := f.RecoverBundle(t.Context(), "archive", digest, base+suffix); err == nil {
			t.Errorf("accepted unclean recovery destination %q", suffix)
		}
		for _, path := range []string{"/rescue", "/disk/rescue"} {
			if _, err := os.Lstat(base + path); !os.IsNotExist(err) {
				t.Errorf("unexpected recovery output at %s: %v", path, err)
			}
		}
	}
	dest := base + "/current/rescue"
	must(t, f.RecoverBundle(t.Context(), "archive", digest, dest))
	reject(t, f.RecoverBundle(t.Context(), "archive", digest, dest))
	for _, name := range []string{"safe.yaml", "private/safe.agekey", "keychain.age"} {
		_, err := os.Stat(base + "/disk/current/rescue/" + name)
		must(t, err)
	}
}
