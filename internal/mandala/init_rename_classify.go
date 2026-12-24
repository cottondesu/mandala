package mandala

import (
	"errors"
	"fmt"
	"syscall"
)

// Linux errno values of a failed renameat2 that mean the method is unavailable
// rather than refused. They are spelled numerically because this file is built
// on every platform and each platform numbers its errors differently.
const (
	linuxEPERM      = 1
	linuxEINVAL     = 22
	linuxENOSYS     = 38
	linuxEOPNOTSUPP = 95
)

// initRenameFailure classifies the errno of a failed renameat2(2) with
// RENAME_NOREPLACE. A file system without the flag, such as NFS, 9p or some
// FUSE file systems, answers EINVAL; a kernel without the syscall answers
// ENOSYS; a seccomp profile that does not know the syscall answers EPERM. Each
// is a demonstrably unsupported result, so the returned error also matches
// errors.ErrUnsupported and publishInitState advances to the hard link without
// giving up no-clobber publication. Any other errno is reported as returned:
// it does not prove that the method is unavailable.
func initRenameFailure(errno syscall.Errno) error {
	switch errno {
	case linuxEPERM, linuxEINVAL, linuxENOSYS, linuxEOPNOTSUPP:
		return fmt.Errorf("renameat2: %w (%w)", errno, errors.ErrUnsupported)
	default:
		return fmt.Errorf("renameat2: %w", errno)
	}
}
