//go:build !linux

package server

import "os"

func makeRestoreRoot(path string) error { return os.Mkdir(path, 0700) }
