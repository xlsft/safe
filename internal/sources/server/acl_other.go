//go:build !darwin

package server

// Linux POSIX ACLs already travel as extended attributes.
func readDarwinACL(string) ([]byte, error) { return nil, nil }

func restoreDarwinACL(string, []byte) error { return nil }
