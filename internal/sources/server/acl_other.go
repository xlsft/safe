//go:build !darwin

package server

// Linux POSIX ACLs already travel as extended attributes.
func restoreDarwinACL(string, []byte) error { return nil }
