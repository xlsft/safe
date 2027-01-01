package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestReloadRepositoryBlock(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()

	next := a.Config()
	store := next.Stores["archive"]
	for _, size := range []string{"8Mi", "", "0MiB", "3MiB", "8MiB/s", "128MiB", "1GiB"} {
		store.Repository.Block = size
		next.Stores["archive"] = store
		err = a.Reload(t.Context(), next)
		if err == nil || !strings.Contains(err.Error(), "stores.archive.repository.block") {
			t.Errorf("block %q: %v", size, err)
		}
	}
	if got := a.Config().Stores["archive"].Repository.Block; got != "8MiB" {
		t.Fatalf("default block changed to %q", got)
	}
	for _, size := range []string{"1MiB", "2MiB", "4MiB", "8MiB", "16MiB", "32MiB", "64MiB"} {
		store.Repository.Block = size
		next.Stores["archive"] = store
		must(t, a.Reload(t.Context(), next))
	}
}
