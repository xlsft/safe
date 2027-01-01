package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// An initial setup may lack several directories. Resolve the deepest existing
// component, including a final symlink. A dangling link must fail closed.
func resolvePath(path string) (string, error) {
	p := path
	for {
		_, err := os.Lstat(p)
		if !os.IsNotExist(err) || p == filepath.Dir(p) {
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return "", err
			}
			return filepath.Join(real, strings.TrimPrefix(path, p)), nil
		}
		p = filepath.Dir(p)
	}
}

// CheckKeychain checks both configured and physical locations. Repeat this
// before using the key since a mount or symlink may change after validation.
func (r Runtime) CheckKeychain(file, identity string) error {
	unsafe := errors.New("keychain.identity: place unlock identity outside state and cache, separate from keychain.file")
	key, err := resolvePath(identity)
	if err != nil {
		return fmt.Errorf("keychain.identity: %w", err)
	}
	bundle, err := resolvePath(file)
	if err != nil {
		return fmt.Errorf("keychain.file: %w", err)
	}
	keyInfo, _ := os.Stat(key)
	bundleInfo, _ := os.Stat(bundle)
	if file == identity || key == bundle || os.SameFile(keyInfo, bundleInfo) {
		return unsafe
	}
	roots := [2]string{r.State, r.Cache}
	for i, dir := range roots {
		if dir == "" {
			continue
		}
		root, err := resolvePath(dir)
		if err != nil {
			return fmt.Errorf("runtime: %w", err)
		}
		if Inside(identity, dir) || insidePhysical(key, root) {
			return unsafe
		}
		roots[i] = root
	}
	state, cache := roots[0], roots[1]
	if state != "" && cache != "" && (insidePhysical(state, cache) || insidePhysical(cache, state)) {
		return errors.New("runtime: overlapping state and cache")
	}
	return nil
}

// Compare resolved paths, including missing suffixes. A differently cased
// path or a bind mount can also alias an existing directory.
func insidePhysical(path, root string) bool {
	if Inside(path, root) {
		return true
	}
	if info, err := os.Stat(root); err == nil {
		for p := path; p != filepath.Dir(p); p = filepath.Dir(p) {
			parent, _ := os.Stat(p)
			if os.SameFile(parent, info) {
				return true
			}
		}
	}
	return false
}
