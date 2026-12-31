package secret

import (
	"os"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestKeychainRechecksAliasesBeforeInitAndRead(t *testing.T) {
	d := t.TempDir()
	var cfg config.Config
	cfg.Runtime.State, cfg.Runtime.Cache = d+"/state", d+"/cache"
	cfg.Keychain.Identity = d + "/alias/unlock"
	cfg.Defaults()
	check(t, os.Mkdir(cfg.Runtime.State, 0700))
	check(t, cfg.Validate())
	chain := From(&cfg)
	check(t, os.Symlink(cfg.Runtime.State, d+"/alias"))
	reject(t, chain.Init())
	if _, err := os.Stat(cfg.Runtime.State + "/unlock"); !os.IsNotExist(err) {
		t.Fatal("init left an unlock key in state")
	}
	check(t, os.Remove(d+"/alias"))
	check(t, os.Symlink(d+"/private", d+"/alias"))
	check(t, os.Mkdir(d+"/private", 0700))
	check(t, chain.Init())
	check(t, chain.Put("example", []byte("ok")))
	check(t, os.Rename(d+"/private", cfg.Runtime.Cache))
	check(t, os.Remove(d+"/alias"))
	check(t, os.Symlink(cfg.Runtime.Cache, d+"/alias"))
	_, err := chain.Resolve(config.Secret{Key: "example"})
	reject(t, err)
	reject(t, chain.Put("example", []byte("changed")))
}
