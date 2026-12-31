//go:build !linux

package server

import "os"

func makeRestoreRoot(path string) error { return os.Mkdir(path, 0700) }

func restoreAccessACL(string, map[string][]byte) error { return nil }
