package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/sources/server"
)

func excludePrivate(c *config.Config, access *server.Access) error {
	v := &access.Server
	root, err := filepath.EvalSymlinks(v.Root)
	if err != nil {
		return err
	}
	v.Root = root
	v.Exclude = append([]string(nil), v.Exclude...)
	for _, path := range append(secret.Paths(c), c.Runtime.State, c.Runtime.Cache) {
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
