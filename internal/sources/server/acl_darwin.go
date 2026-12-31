package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ATTR_CMN_EXTENDED_SECURITY is an attrreference_t followed by a
// kauth_filesec (sys/attr.h, sys/kauth.h). Archive only its kauth_acl,
// leaving ownership to Lchown. Both supported Darwin architectures are LE.
const (
	refSize       = 8
	fileSecPrefix = 4 + 2*16 // magic, owner and group GUIDs
	fileSecMagic  = 0x012cc16d
	aclHeader     = 8 // entry count and flags
	aceSize       = 24
	maxACEs       = 128
	maxACL        = aclHeader + maxACEs*aceSize
)

func securityAttrs() unix.Attrlist {
	return unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
}

func validACL(acl []byte) bool {
	return len(acl) >= aclHeader && len(acl) <= maxACL &&
		len(acl) == aclHeader+int(binary.LittleEndian.Uint32(acl))*aceSize
}

func readDarwinACL(path string) ([]byte, error) {
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	attrs := securityAttrs()
	var buf [4 + refSize + fileSecPrefix + maxACL]byte
	// x/sys exposes Setattrlist but lacks a getattrlist wrapper.
	_, _, errno := syscall.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_NOFOLLOW, 0)
	if errno != 0 {
		return nil, errno
	}
	return decodeDarwinACL(buf[:])
}

func decodeDarwinACL(buf []byte) ([]byte, error) {
	if len(buf) < 4+refSize {
		return nil, unix.EINVAL
	}
	n := int(binary.LittleEndian.Uint32(buf))
	offset := int(binary.LittleEndian.Uint32(buf[4:]))
	size := int(binary.LittleEndian.Uint32(buf[8:]))
	if n != 4+refSize+size || offset != refSize || n > len(buf) {
		return nil, unix.EINVAL
	}
	if size == 0 {
		return nil, nil
	}
	sec := buf[4+refSize : n]
	if size < fileSecPrefix || binary.LittleEndian.Uint32(sec) != fileSecMagic || !validACL(sec[fileSecPrefix:]) {
		return nil, unix.EINVAL
	}
	return bytes.Clone(sec[fileSecPrefix:]), nil
}

func restoreDarwinACL(path string, acl []byte) error {
	want := acl
	if len(acl) == 0 {
		// A new child can inherit permissions from the restore destination.
		current, err := readDarwinACL(path)
		if err != nil || len(current) == 0 {
			return err
		}
		acl = make([]byte, aclHeader)
		binary.LittleEndian.PutUint32(acl, 0xffffffff) // KAUTH_FILESEC_NOACL
	} else if !validACL(acl) {
		return unix.EINVAL
	}
	buf := make([]byte, refSize+fileSecPrefix+len(acl))
	binary.LittleEndian.PutUint32(buf, refSize)
	binary.LittleEndian.PutUint32(buf[4:], uint32(len(buf)-refSize))
	binary.LittleEndian.PutUint32(buf[refSize:], fileSecMagic)
	copy(buf[refSize+fileSecPrefix:], acl)
	attrs := securityAttrs()
	if err := unix.Setattrlist(path, &attrs, buf, unix.FSOPT_NOFOLLOW); err != nil {
		return err
	}
	got, err := readDarwinACL(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, got) {
		return errors.New("restored ACL differs from snapshot")
	}
	return nil
}
