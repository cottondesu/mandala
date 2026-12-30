package main

import (
	"errors"
	"fmt"
)

// The owner and mode rules assume that the file system stores the permission
// bits this run creates and enforces them for other users. That holds only on
// local file systems whose semantics are documented, so an output parent is
// accepted only on one of the types below. The decision is an allow-list: a
// type that has not been verified, a network or FUSE provider, and a volume
// that projects its own ownership are refused before the evidence directory
// is created.

// Darwin mount flags (sys/mount.h).
const (
	darwinMntLocal           = 0x00001000
	darwinMntIgnoreOwnership = 0x00200000
)

// darwinFilesystemSupported reports whether a Darwin volume of the given type
// (f_fstypename) and mount flags (f_flags) stores ownership and enforces
// permission bits: a local APFS or HFS+ volume that does not ignore ownership.
func darwinFilesystemSupported(fstype string, flags uint64) error {
	switch fstype {
	case "apfs", "hfs":
	default:
		return fmt.Errorf("file system type %q", fstype)
	}
	if flags&darwinMntLocal == 0 {
		return errors.New("the volume is not local")
	}
	if flags&darwinMntIgnoreOwnership != 0 {
		return errors.New("the volume ignores file ownership")
	}
	return nil
}

// darwinFilesystemName returns the NUL-terminated f_fstypename field of a
// Darwin statfs record as text.
func darwinFilesystemName(name [16]int8) string {
	text := make([]byte, 0, len(name))
	for _, c := range name {
		if c == 0 {
			break
		}
		text = append(text, byte(c))
	}
	return string(text)
}

// Linux file system magic numbers (include/uapi/linux/magic.h). 0xEF53 is
// reported by ext2, ext3 and ext4 alike; all of them enforce permission bits.
const (
	linuxExtMagic       = 0xEF53
	linuxXfsMagic       = 0x58465342
	linuxBtrfsMagic     = 0x9123683E
	linuxTmpfsMagic     = 0x01021994
	linuxOverlayfsMagic = 0x794C7630
)

// linuxFilesystemSupported reports whether a Linux file system with the statfs
// magic number is a documented local type that enforces permission bits.
func linuxFilesystemSupported(magic uint64) error {
	switch magic {
	case linuxExtMagic, linuxXfsMagic, linuxBtrfsMagic, linuxTmpfsMagic, linuxOverlayfsMagic:
		return nil
	}
	return fmt.Errorf("file system magic 0x%X", magic)
}

// outputParentFilesystem reports the file system holding an opened directory,
// as fstatfs sees it through that descriptor. It returns a short description,
// or an error naming the type when the output parent is on a file system this
// collector refuses. It is replaced in tests.
var outputParentFilesystem = inspectOutputParentFilesystem

// requireSupportedFilesystem refuses an output parent on a file system whose
// semantics this collector does not rely on. It runs on the pinned parent,
// after the owner and mode rules and before the evidence directory is created.
func (o *outputDir) requireSupportedFilesystem() error {
	opened, err := o.parent.Open(".")
	if err != nil {
		return fmt.Errorf("-output parent %s could not be inspected: %v; no evidence was written", o.parentPath, err)
	}
	defer opened.Close()
	if _, err := outputParentFilesystem(opened); err != nil {
		return fmt.Errorf("-output parent %s is on an unsupported filesystem: %v; no evidence was written", o.parentPath, err)
	}
	return nil
}
