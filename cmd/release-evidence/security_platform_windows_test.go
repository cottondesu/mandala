//go:build windows

package main

import (
	"errors"
	"syscall"
)

// errorSharingViolation is the native ERROR_SHARING_VIOLATION (32, winerror.h).
// The standard syscall package does not export it under that name.
const errorSharingViolation = syscall.Errno(32)

// isSharingViolation reports whether err is the native ERROR_SHARING_VIOLATION
// (32), as used by the Windows output-directory setup fixtures.
func isSharingViolation(err error) bool {
	return errors.Is(err, errorSharingViolation)
}

func nativeReproMoveErrno(err error) (syscall.Errno, string) {
	switch {
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED):
		return syscall.ERROR_ACCESS_DENIED, reproMoveErrnoName(syscall.ERROR_ACCESS_DENIED)
	case isSharingViolation(err):
		return errorSharingViolation, reproMoveErrnoName(errorSharingViolation)
	default:
		return 0, ""
	}
}
