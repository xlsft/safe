package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestReloadUnreadableIncludeDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "safe.yaml")
	const pattern = "groups/*/*.yaml"
	must(t, os.WriteFile(file, []byte(`include: ['`+pattern+`']
stores:
  archive:
    s3: {profile: default, bucket: test-archive}
    repository: {identity: {file: /tmp/key}}
`), 0600))
	for _, name := range []string{"db", "web"} {
		group := filepath.Join(dir, "groups", name)
		must(t, os.MkdirAll(group, 0700))
		source := fmt.Sprintf(`sources:
  %s:
    server: {local: true, root: /srv/%s}
    schedule: {every: 1h}
    to: archive
`, name, name)
		must(t, os.WriteFile(filepath.Join(group, "source.yaml"), []byte(source), 0600))
	}
	c, err := config.Load(file)
	must(t, err)
	app, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer app.Close()

	db := filepath.Join(dir, "groups", "db")
	must(t, os.Chmod(db, 0000))
	defer os.Chmod(db, 0700)
	if _, err := os.ReadDir(db); err == nil {
		t.Skip("requires a user without permission to read mode 0000 directories")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	reload := func() error {
		next, err := config.Load(file)
		if err != nil {
			return err
		}
		return app.Reload(t.Context(), next)
	}
	active := app.activeConfig()
	if err := reload(); !errors.Is(err, os.ErrPermission) ||
		!strings.Contains(err.Error(), pattern) || !strings.Contains(err.Error(), "groups/db") {
		t.Errorf("expected permission error identifying pattern and directory, got %v", err)
	}
	if app.activeConfig() != active || len(app.Config().Sources) != 2 {
		t.Error("reload replaced the original inventory")
	}
	must(t, os.Chmod(db, 0700))
	must(t, reload())
}
