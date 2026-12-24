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
// (32). It is the only error a test tolerates on the exact rename of a
// directory this code holds a handle on, and it then takes the sharing-denied
// branch with a control. ERROR_ACCESS_DENIED is never tolerated.
func isSharingViolation(err error) bool {
	return errors.Is(err, errorSharingViolation)
}
