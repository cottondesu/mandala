//go:build linux && (amd64 || arm64)

package mandala

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Prefer renameat2 on Linux because filesystems without a link operation
// may report EPERM for linkat, which is also a genuine permission failure.
// File systems without RENAME_NOREPLACE answer EINVAL; initRenameFailure
// classifies that result as unsupported so the hard link is still tried.
const preferInitRename = true

func renameInitStateNoReplace(dir *os.Root, name string, _ os.FileInfo) error {
	const renameNoReplace = 1
	const sysRenameat2AMD64 = 316 // Linux amd64 syscall ABI
	const sysRenameat2ARM64 = 276 // Linux arm64 syscall ABI
	number := uintptr(sysRenameat2AMD64)
	if runtime.GOARCH == "arm64" {
		number = sysRenameat2ARM64
	}

	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	from, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	to, err := syscall.BytePtrFromString("state.json")
	if err != nil {
		return err
	}
	fd := parent.Fd()
	_, _, errno := syscall.Syscall6(number, fd, uintptr(unsafe.Pointer(from)), fd, uintptr(unsafe.Pointer(to)), renameNoReplace, 0)
	if errno != 0 {
		return initRenameFailure(errno)
	}
	return nil
}
