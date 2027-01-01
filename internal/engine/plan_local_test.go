package engine

import (
	"os"
	"runtime"
	"testing"

	"github.com/xlsft/safe/config"
	"golang.org/x/sys/unix"
)

func TestPlanChecksLocalSelection(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	for _, mode := range []string{"file", "mount", "include", "private"} {
		t.Run(mode, func(t *testing.T) {
			c := f.App.Config()
			v := c.Sources["web"].Server
			switch mode {
			case "file":
				v.Root += "/item"
			case "mount":
				v.Mounts = []string{"/missing"}
			case "include":
				v.Include = []string{"/missing"}
			case "private":
				v.Root = c.Runtime.State
			}
			app, err := Open(ctx, c, Options{})
			must(t, err)
			defer app.Close()
			_, err = app.Plan(ctx, "web")
			reject(t, err)
		})
	}
}

func TestPlanChecksLocalParentWithoutRunningHooks(t *testing.T) {
	c, err := config.Load("../../examples/network/gitlab.yaml")
	must(t, err)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	root := t.TempDir()
	must(t, os.Mkdir(root+"/dir", 0700))
	must(t, os.WriteFile(root+"/dir/item", nil, 0600))
	must(t, os.Symlink("dir", root+"/link"))
	must(t, unix.Mkfifo(root+"/pipe", 0600))
	c.Keychain.File = c.Runtime.State + "/private"
	must(t, os.WriteFile(c.Keychain.File, nil, 0600))
	must(t, os.Link(c.Keychain.File, root+"/alias"))

	v := c.Sources["system"].Server
	v.Root = root
	probe := func(include ...string) error {
		v.Include = include
		app, err := Open(t.Context(), c, Options{AllowHooks: true})
		must(t, err)
		defer app.Close()
		_, err = app.Plan(t.Context(), "system")
		return err
	}
	must(t, probe())
	must(t, probe("/", "/dir", "/dir/item", "/link"))
	for _, path := range []string{"/missing", "/link/item", "/alias", "/pipe"} {
		reject(t, probe(path))
	}
	v.Hooks.Before = []string{"/usr/bin/touch", root + "/ran"}
	must(t, probe("/dir/item"))
	if _, err := os.Stat(root + "/ran"); !os.IsNotExist(err) {
		t.Fatal("plan ran a hook")
	}
	if runtime.GOOS == "linux" {
		v.Root, v.Mounts = "/proc", []string{"/"}
		must(t, probe("/self"))
	}
}
