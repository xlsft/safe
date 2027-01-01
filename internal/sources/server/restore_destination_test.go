package server

import (
	"os"
	"testing"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestRestoreDestinationAliases(t *testing.T) {
	base, src := t.TempDir(), t.TempDir()
	ok(t, os.MkdirAll(base+"/disk/current", 0700))
	ok(t, os.Symlink("disk/current", base+"/current"))
	ok(t, os.Mkdir(base+"/rescue", 0700))
	const attr = "user.rescue"
	for dir, value := range map[string]string{src: "stored", base + "/rescue": "original"} {
		ok(t, os.WriteFile(dir+"/item", nil, 0600))
		if err := unix.Lsetxattr(dir+"/item", attr, []byte(value), 0); err == unix.ENOTSUP {
			t.Skip("extended attributes unavailable")
		} else {
			ok(t, err)
		}
	}
	restore := func(dest string) error {
		return Restore(t.Context(), dest, func(s Sink) error {
			return Capture(t.Context(), config.Server{Root: src}, s)
		})
	}
	// The kernel resolves current/.. to disk, while filepath.Join drops both components.
	for _, suffix := range []string{"/current/../rescue", "/disk/./rescue", "/disk//rescue", "/disk/rescue/"} {
		if err := restore(base + suffix); err == nil {
			t.Errorf("accepted unclean destination %q", suffix)
		}
		if _, err := os.Lstat(base + "/disk/rescue"); !os.IsNotExist(err) {
			t.Errorf("unclean destination created output: %v", err)
		}
	}
	ok(t, restore(base+"/current/rescue"))
	bad(t, restore(base+"/current/rescue"))
	for path, want := range map[string]string{"/rescue/item": "original", "/disk/current/rescue/item": "stored"} {
		got, err := attrs(base + path)
		ok(t, err)
		if string(got[attr]) != want {
			t.Errorf("%s attribute = %q, want %q", path, got[attr], want)
		}
	}
}
