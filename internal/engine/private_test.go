package engine

import (
	"io"
	"os"
	"slices"
	"testing"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
)

func TestCaptureExcludesPrivateAliases(t *testing.T) {
	c, err := config.Load("../../examples/fleet/safe.yaml")
	must(t, err)
	d := t.TempDir()
	tree, alias := d+"/tree", d+"/alias"
	must(t, os.Mkdir(tree, 0700))
	must(t, os.Symlink(tree, alias))
	c.Runtime.State = tree + "/state"
	c.Runtime.Cache = alias + "/cache"
	c.Keychain.File = tree + "/keychain"
	c.Keychain.Identity = d + "/unlock"
	must(t, os.Symlink(tree+"/identity", c.Keychain.Identity))
	must(t, os.MkdirAll(c.Runtime.State+"/nested", 0700))
	must(t, os.Mkdir(c.Runtime.Cache, 0700))
	c.Receive = map[string]config.Receiver{"test": {Maintenance: config.Secret{File: alias + "/maintenance"}}}
	store := c.Stores["archive"]
	store.Repository.Identity.File = tree + "/repository"
	c.Stores["archive"] = store
	for _, file := range []string{"ordinary", "manual", "state/data", "cache/data", "keychain", "identity", "maintenance", "repository"} {
		must(t, os.WriteFile(tree+"/"+file, []byte(file), 0600))
	}
	must(t, os.Link(tree+"/identity", tree+"/duplicate"))
	capture := func(root string) error {
		src := config.Source{Server: &config.Server{Local: true, Root: root, Exclude: []string{"/manual"}}}
		var names []string
		err := new(App).capture(t.Context(), c, "web", src, func(ent repo.Entry, _ io.Reader) error {
			names = append(names, string(ent.Path))
			return nil
		})
		if err == nil && !slices.Equal(names, []string{".", "ordinary"}) {
			t.Fatalf("%s captured %q", root, names)
		}
		return err
	}
	must(t, capture(tree))
	must(t, capture(alias))
	reject(t, capture(alias+"/state/nested"))
	reject(t, capture(tree+"/cache"))
	reject(t, capture(d+"/missing"))
	must(t, os.Symlink(d+"/loop", d+"/loop"))
	c.Keychain.File = d + "/loop"
	reject(t, capture(tree))
}

func TestPrivateRootRejectedBeforeHooks(t *testing.T) {
	c, e := config.Load("../../safe.yaml")
	must(t, e)
	c.Runtime.State = t.TempDir()
	s := c.Sources["web"]
	s.Server = &config.Server{Local: true, Root: c.Runtime.State}
	marker := t.TempDir() + "/started"
	s.Server.Hooks.Before = []string{"/usr/bin/touch", marker}
	reject(t, new(App).capture(t.Context(), c, "web", s, nil))
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("hook ran before rejecting private root")
	}
}
