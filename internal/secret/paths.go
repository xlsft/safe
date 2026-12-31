package secret

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/xlsft/safe/config"
)

// ClientFiles locates the current user’s network keychain and profile directory.
func ClientFiles() (Chain, string, error) {
	dir := os.Getenv("SAFE_HOME")
	if dir == "" {
		base, e := os.UserConfigDir()
		if e != nil {
			return Chain{}, "", e
		}
		dir = filepath.Join(base, "safe")
	}
	key := os.Getenv("SAFE_CLIENT_IDENTITY")
	if key == "" {
		key = filepath.Join(dir, "private", "client.agekey")
	}
	return Chain{File: filepath.Join(dir, "client.age"), Key: key}, dir, nil
}

// Paths lists the local key and credential files protected during capture and
// scratch cleanup. Callers must also check aliases of these paths.
func Paths(c *config.Config) []string {
	paths := []string{c.Keychain.File, c.Keychain.Identity}
	if client, _, err := ClientFiles(); err == nil {
		paths = append(paths, client.File, client.Key)
	} else {
		// A service without a home directory may still have an explicit key.
		paths = append(paths, os.Getenv("SAFE_CLIENT_IDENTITY"))
	}
	if c.Recovery != nil {
		paths = append(paths, c.Recovery.Recipient)
	}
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
	return slices.DeleteFunc(paths, func(path string) bool { return path == "" })
}
