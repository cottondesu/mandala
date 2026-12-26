//go:build darwin

package main

import (
	"fmt"
	"os"
	"syscall"
)

// inspectOutputParentFilesystem identifies the volume holding the opened
// directory through fstatfs on that descriptor and applies the Darwin rule:
// a local APFS or HFS+ volume that enforces ownership is accepted, and every
// other volume, including exFAT, MS-DOS and network mounts, is refused.
func inspectOutputParentFilesystem(opened *os.File) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(opened.Fd()), &st); err != nil {
		return "", fmt.Errorf("fstatfs: %w", err)
	}
	name := darwinFilesystemName(st.Fstypename)
	return name, darwinFilesystemSupported(name, uint64(st.Flags))
}
