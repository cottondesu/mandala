//go:build windows

package mandala

import (
	"errors"
	"syscall"
)

// errorInvalidHandle is the Windows error ERROR_INVALID_HANDLE (6). A closed
// native handle answers GetFileType, which os.File.Stat uses, with this
// error instead of os.ErrClosed.
const errorInvalidHandle = syscall.Errno(6)

// closedMetadataHandleError reports whether a metadata handle answered with
// the error Windows gives for a handle that was already closed. An open
// handle answers with nil and any other error is not a release.
func closedMetadataHandleError(err error) bool {
	return errors.Is(err, errorInvalidHandle)
}
