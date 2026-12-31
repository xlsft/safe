package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/sources/server"
)

func privatePaths(c *config.Config) []string {
	paths := []string{c.Runtime.State, c.Runtime.Cache, c.Keychain.File, c.Keychain.Identity}
	for _, store := range c.Stores {
		paths = append(paths, store.Repository.Identity.File, store.S3.Credentials.File)
	}
	for _, src := range c.Sources {
		if src.Server != nil {
			paths = append(paths, src.Server.Identity.File)
		}
		if src.S3 != nil {
			paths = append(paths, src.S3.Credentials.File)
		}
	}
	for _, receiver := range c.Receive {
		paths = append(paths, receiver.Maintenance.File)
	}
	for _, integration := range c.Integrations {
		if v := integration.Webhook; v != nil {
			paths = append(paths, v.Token.File)
		}
		if v := integration.Heartbeat; v != nil {
			paths = append(paths, v.URL.File)
		}
		if v := integration.Telegram; v != nil {
			paths = append(paths, v.Token.File)
		}
	}
	return paths
}

func excludePrivate(c *config.Config, access *server.Access) error {
	v := &access.Server
	root, err := filepath.EvalSymlinks(v.Root)
	if err != nil {
		return err
	}
	v.Root = root
	v.Exclude = append([]string(nil), v.Exclude...)
	for _, path := range privatePaths(c) {
		if path == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			info, err := os.Stat(resolved)
			if err != nil {
				return err
			}
			access.Private = append(access.Private, info)
		} else if !os.IsNotExist(err) {
			return err
		}
		for i, p := range []string{path, resolved} {
			if p == "" || i == 1 && p == path {
				continue
			}
			if config.Inside(root, p) {
				return fmt.Errorf("refusing to capture private Safe path %s", root)
			}
			if config.Inside(p, root) {
				v.Exclude = append(v.Exclude, strings.TrimPrefix(p, strings.TrimSuffix(root, "/")))
			}
		}
	}
	return nil
}
