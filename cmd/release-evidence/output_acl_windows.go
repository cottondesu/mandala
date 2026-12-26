package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const seDACLProtected = 0x1000

var (
	getSecurityInfo              = advapi32.NewProc("GetSecurityInfo")
	getSecurityDescriptorControl = advapi32.NewProc("GetSecurityDescriptorControl")
)

type windowsFileSecurity struct {
	handle  syscall.Handle
	control uint16
	owner   *syscall.SID
	dacl    *windowsACL
}

type windowsACL struct {
	revision, reserved byte
	size, aceCount     uint16
	reserved2          uint16
}

// readWindowsFileSecurity queries the object through its already-open handle.
// On success the caller releases handle with LocalFree.
func readWindowsFileSecurity(f *os.File) (windowsFileSecurity, error) {
	for _, proc := range []*syscall.LazyProc{getSecurityInfo, getSecurityDescriptorControl} {
		if err := proc.Find(); err != nil {
			return windowsFileSecurity{}, err
		}
	}
	var d windowsFileSecurity
	const seFileObject = 1
	const descriptorParts = 1 | 2 | 4 // OWNER, GROUP and DACL_SECURITY_INFORMATION
	status, _, _ := getSecurityInfo.Call(f.Fd(), seFileObject, descriptorParts,
		uintptr(unsafe.Pointer(&d.owner)), 0, uintptr(unsafe.Pointer(&d.dacl)), 0,
		uintptr(unsafe.Pointer(&d.handle)))
	runtime.KeepAlive(f)
	if status != 0 {
		return windowsFileSecurity{}, fmt.Errorf("GetSecurityInfo: %w", syscall.Errno(status))
	}
	if d.handle == 0 {
		return windowsFileSecurity{}, errors.New("GetSecurityInfo returned no descriptor")
	}

	var revision uint32
	ok, _, err := getSecurityDescriptorControl.Call(uintptr(d.handle), uintptr(unsafe.Pointer(&d.control)),
		uintptr(unsafe.Pointer(&revision)))
	if ok == 0 {
		_, _ = syscall.LocalFree(d.handle)
		return windowsFileSecurity{}, fmt.Errorf("GetSecurityDescriptorControl: %w", err)
	}
	return d, nil
}
