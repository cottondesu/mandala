package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// The Windows Go runtime and syscall packages register these three DLLs as
// system DLLs, so syscall.LoadDLL restricts the search to the system directory.
var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")

	getFinalPathNameByHandle  = kernel32.NewProc("GetFinalPathNameByHandleW")
	getVolumeInformation      = kernel32.NewProc("GetVolumeInformationByHandleW")
	getDriveType              = kernel32.NewProc("GetDriveTypeW")
	openThreadToken           = advapi32.NewProc("OpenThreadToken")
	convertSecurityDescriptor = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	ntCreateFile              = ntdll.NewProc("NtCreateFile")
	rtlNtStatusToDosError     = ntdll.NewProc("RtlNtStatusToDosErrorNoTeb")
)

const (
	filePersistentACLs        = 0x00000008
	volumeNameGUID            = 0x1
	fileNameOpened            = 0x8
	driveRemovable            = 2
	driveFixed                = 3
	objCaseInsensitive        = 0x00000040
	objDontReparse            = 0x00001000
	fileCreate                = 2
	fileCreated               = 2
	fileDirectoryFile         = 0x00000001
	fileSynchronousNonalert   = 0x00000020
	fileOpenReparsePoint      = 0x00200000
	statusObjectNameCollision = 0xc0000035
	errorNoToken              = syscall.Errno(1008)
)

type ntUnicodeString struct {
	length, maximumLength uint16
	buffer                *uint16
}

type ntObjectAttributes struct {
	length             uint32
	rootDirectory      syscall.Handle
	objectName         *ntUnicodeString
	attributes         uint32
	securityDescriptor syscall.Handle
	securityQoS        unsafe.Pointer
}

type ntIOStatusBlock struct {
	status      uintptr // union of NTSTATUS and PVOID
	information uintptr
}

// establishmentTrust creates an exclusive, protected directory on a supported
// volume and accepts a Go Root only after matching it against the live native
// creation handle. No ordinary parent DACL rule is needed for that handoff.
func establishmentTrust(o *outputDir, repoRoot string, hooks outputSetupHooks) error {
	anchor, _, err := splitOutputParent(o.parentPath)
	if err != nil {
		return o.untrustedParent(fmt.Errorf("%s: %w", o.parentPath, err))
	}
	if strings.HasPrefix(anchor, `\\`) {
		return o.untrustedParent(errors.New("a local NTFS volume is required"))
	}
	if err := o.prepareParent(repoRoot, nil); err != nil {
		return err
	}

	parent, err := o.parent.Open(".")
	if err != nil {
		return o.untrustedParent(err)
	}
	defer parent.Close()
	if err := requireLocalNTFS(parent); err != nil {
		return o.untrustedParent(err)
	}
	if !validWindowsOutputLeaf(o.base) {
		return o.mkdirError(&os.PathError{Op: "mkdir", Path: o.path, Err: errUnsupportedPathForm})
	}
	// Preserve the collision diagnostic for any obvious existing entry,
	// including a reparse point. FILE_CREATE still enforces exclusivity.
	if _, err := o.parent.Lstat(o.base); err == nil {
		return o.mkdirError(fs.ErrExist)
	}

	created, err := createWindowsOutputDir(parent, o.base)
	if err != nil {
		return o.mkdirError(&os.PathError{Op: "mkdir", Path: o.path, Err: err})
	}
	defer created.Close()
	if hooks.afterMkdir != nil {
		if err := hooks.afterMkdir(o.parent, o.base); err != nil {
			return err
		}
	}
	if err := o.acceptWindowsOutputDir(created); err != nil {
		return err
	}
	o.establishmentVerified = true
	return nil
}

func (o *outputDir) acceptWindowsOutputDir(created *os.File) error {
	descriptor, err := readWindowsFileSecurity(created)
	if err != nil {
		return o.privateDirectoryError(err)
	}
	defer syscall.LocalFree(descriptor.handle)
	if descriptor.dacl == nil || descriptor.control&seDACLProtected == 0 {
		return o.privateDirectoryError(errors.New("Windows did not apply a protected DACL"))
	}
	return o.openRetainedChild(created)
}

func requireLocalNTFS(parent *os.File) error {
	for _, proc := range []*syscall.LazyProc{getVolumeInformation, getFinalPathNameByHandle, getDriveType} {
		if err := proc.Find(); err != nil {
			return err
		}
	}
	var fsName [32]uint16
	var flags uint32
	ok, _, err := getVolumeInformation.Call(parent.Fd(), 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&fsName[0])), uintptr(len(fsName)))
	runtime.KeepAlive(parent)
	if ok == 0 {
		return fmt.Errorf("GetVolumeInformationByHandleW: %w", err)
	}
	if syscall.UTF16ToString(fsName[:]) != "NTFS" || flags&filePersistentACLs == 0 {
		return errors.New("an NTFS volume with persistent ACLs is required")
	}

	// A GUID volume name comes from the held object. Validate it against the
	// local mount manager, without treating a mapped drive letter as local.
	const maxPath = 32768 // extended-length Windows path limit, in UTF-16 code units
	path := make([]uint16, maxPath)
	n, _, err := getFinalPathNameByHandle.Call(parent.Fd(), uintptr(unsafe.Pointer(&path[0])),
		uintptr(len(path)), volumeNameGUID|fileNameOpened)
	runtime.KeepAlive(parent)
	if n == 0 {
		return fmt.Errorf("GetFinalPathNameByHandleW: %w", err)
	}
	if n >= uintptr(len(path)) {
		return errors.New("cannot verify the volume GUID of the output parent")
	}
	root, _, found := strings.Cut(syscall.UTF16ToString(path[:n]), `}`+`\`)
	if !found || !strings.HasPrefix(root, `\\?\Volume{`) || len(root) != len(`\\?\Volume{`)+36 {
		return errors.New("the output parent does not have a local volume GUID")
	}
	// Use only the volume root reported for the handle, never the directory
	// path or the user-supplied drive letter.
	name, err := syscall.UTF16PtrFromString(root + `}\`)
	if err != nil {
		return err
	}
	driveType, _, _ := getDriveType.Call(uintptr(unsafe.Pointer(name)))
	if driveType != driveFixed && driveType != driveRemovable {
		return errors.New("the output parent's volume is not a local disk")
	}
	return nil
}

func validWindowsOutputLeaf(name string) bool {
	return filepath.IsLocal(name) && name != "." && name != ".." &&
		!strings.ContainsAny(name, `\/:*?"<>|`) &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") &&
		strings.IndexFunc(name, func(r rune) bool { return r < 32 }) == -1
}

func createWindowsOutputDir(parent *os.File, leaf string) (*os.File, error) {
	// OpenThreadToken and NtCreateFile must run on the same thread if the
	// collector is impersonating. Fallback is only for ERROR_NO_TOKEN.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sid, err := effectiveWindowsSID()
	if err != nil {
		return nil, err
	}

	// OI and CI pass the rights to files and directories. P prevents the
	// parent DACL from contributing ACEs. SY and BA are LocalSystem and
	// BUILTIN\\Administrators, both trusted on the local machine.
	descriptor, err := windowsSecurityDescriptor("O:" + sid +
		"D:P(A;OICI;FA;;;" + sid + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return nil, err
	}
	defer syscall.LocalFree(descriptor)
	return ntCreateOutputDirectory(parent, leaf, descriptor)
}

func effectiveWindowsSID() (string, error) {
	if err := openThreadToken.Find(); err != nil {
		return "", err
	}
	const currentThread = ^uintptr(1) // GetCurrentThread pseudo-handle
	var token syscall.Token
	ok, _, err := openThreadToken.Call(currentThread, syscall.TOKEN_QUERY, 1, uintptr(unsafe.Pointer(&token)))
	if ok == 0 {
		if !errors.Is(err, errorNoToken) {
			return "", fmt.Errorf("OpenThreadToken: %w", err)
		}
		token, err = syscall.OpenCurrentProcessToken()
		if err != nil {
			return "", fmt.Errorf("OpenProcessToken: %w", err)
		}
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("GetTokenInformation(TokenUser): %w", err)
	}
	return user.User.Sid.String()
}

func windowsSecurityDescriptor(sddl string) (syscall.Handle, error) {
	if err := convertSecurityDescriptor.Find(); err != nil {
		return 0, err
	}
	name, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return 0, err
	}
	var descriptor syscall.Handle
	const sddlRevision = 1
	ok, _, err := convertSecurityDescriptor.Call(uintptr(unsafe.Pointer(name)), sddlRevision,
		uintptr(unsafe.Pointer(&descriptor)), 0)
	if ok == 0 {
		return 0, fmt.Errorf("ConvertStringSecurityDescriptorToSecurityDescriptorW: %w", err)
	}
	if descriptor == 0 {
		return 0, errors.New("Windows returned an empty security descriptor")
	}
	return descriptor, nil
}

// ntCreateOutputDirectory passes only a directory handle and a validated leaf
// to the native create call. It returns ownership of the creation handle.
func ntCreateOutputDirectory(parent *os.File, leaf string, descriptor syscall.Handle) (*os.File, error) {
	if !validWindowsOutputLeaf(leaf) || descriptor == 0 {
		return nil, errUnsupportedPathForm
	}
	for _, proc := range []*syscall.LazyProc{ntCreateFile, rtlNtStatusToDosError} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	name, err := syscall.UTF16FromString(leaf)
	if err != nil {
		return nil, err
	}
	if len(name) > 32767 {
		return nil, errUnsupportedPathForm
	}
	ntName := ntUnicodeString{uint16((len(name) - 1) * 2), uint16(len(name) * 2), &name[0]}
	attrs := ntObjectAttributes{
		rootDirectory:      syscall.Handle(parent.Fd()),
		objectName:         &ntName,
		attributes:         objDontReparse | objCaseInsensitive,
		securityDescriptor: descriptor,
	}
	attrs.length = uint32(unsafe.Sizeof(attrs))
	var handle syscall.Handle
	var ioStatus ntIOStatusBlock
	const fileGenericRead = syscall.STANDARD_RIGHTS_READ | syscall.SYNCHRONIZE | 0x89 // READ_DATA, READ_EA, READ_ATTRIBUTES
	status, _, _ := ntCreateFile.Call(uintptr(unsafe.Pointer(&handle)), fileGenericRead,
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&ioStatus)), 0,
		syscall.FILE_ATTRIBUTE_NORMAL, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		fileCreate, fileDirectoryFile|fileOpenReparsePoint|fileSynchronousNonalert, 0, 0)
	runtime.KeepAlive(parent)
	if uint32(status) != 0 {
		if uint32(status) == statusObjectNameCollision {
			return nil, fs.ErrExist
		}
		errno, _, _ := rtlNtStatusToDosError.Call(uintptr(uint32(status)))
		return nil, fmt.Errorf("NtCreateFile: %w", syscall.Errno(errno))
	}
	if handle == 0 || handle == syscall.InvalidHandle {
		return nil, errors.New("NtCreateFile returned no creation handle")
	}
	if ioStatus.information != fileCreated {
		_ = syscall.CloseHandle(handle)
		return nil, errors.New("NtCreateFile did not create a new directory")
	}
	created := os.NewFile(uintptr(handle), leaf)
	if created == nil {
		_ = syscall.CloseHandle(handle)
		return nil, errors.New("cannot retain the Windows creation handle")
	}
	return created, nil
}

func isRealDirectory(info os.FileInfo) bool {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return info.IsDir() && ok && attrs.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

// splitOutputParent splits a resolved drive or UNC path into its root and
// components. establishmentTrust refuses UNC before walking the parent.
func splitOutputParent(path string) (anchor, rest string, err error) {
	vol := filepath.VolumeName(path)
	switch {
	case len(vol) == 2 && vol[1] == ':':
	case strings.HasPrefix(vol, `\\`) && len(vol) > 2 && vol[2] != '.' && vol[2] != '?':
	default:
		return "", "", errUnsupportedPathForm
	}
	anchor = vol + `\`
	if !strings.HasPrefix(path, anchor) {
		return "", "", errUnsupportedPathForm
	}
	return anchor, strings.TrimPrefix(path, anchor), nil
}
