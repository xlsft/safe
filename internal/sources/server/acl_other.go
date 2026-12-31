//go:build !darwin

package server

import "errors"

// Linux POSIX ACLs already travel as extended attributes.
func readDarwinACL(string) ([]byte, error) { return nil, nil }

func restoreDarwinACL(_ string, acl []byte) error {
	if len(acl) != 0 {
		return errors.New("macOS ACL requires a macOS destination")
	}
	return nil
}
