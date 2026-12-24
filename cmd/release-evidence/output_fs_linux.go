//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

// inspectOutputParentFilesystem identifies the file system holding the opened
// directory through fstatfs on that descriptor and applies the Linux rule:
// the ext family, XFS, Btrfs, tmpfs and overlayfs are accepted, and every
// other file system, including network and FUSE providers, is refused.
func inspectOutputParentFilesystem(opened *os.File) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(opened.Fd()), &st); err != nil {
		return "", fmt.Errorf("fstatfs: %w", err)
	}
	magic := uint64(st.Type)
	return fmt.Sprintf("magic 0x%X", magic), linuxFilesystemSupported(magic)
}
