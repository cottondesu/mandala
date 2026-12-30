package mandala

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// The classic rename information class also works without the POSIX rename
// extensions. Prefer it to probing whether the filesystem supports hard links.
const preferInitRename = true

// ntdll.dll is a Windows KnownDLL already mapped in the process.
var (
	initNTDLL            = syscall.NewLazyDLL("ntdll.dll")
	initNtOpenFile       = initNTDLL.NewProc("NtOpenFile")
	initNtSetInformation = initNTDLL.NewProc("NtSetInformationFile")
)

type initUnicodeString struct {
	length, capacity uint16
	buffer           *uint16
}

type initObjectAttributes struct {
	length        uint32
	rootDirectory syscall.Handle
	objectName    *initUnicodeString
	attributes    uint32
	security, qos uintptr
}

type initIOStatusBlock struct {
	status, information uintptr
}

type initRenameInformation struct {
	replaceIfExists byte
	rootDirectory   syscall.Handle
	fileNameLength  uint32
	fileName        [len("state.json")]uint16
}

func renameInitStateNoReplace(dir *os.Root, name string, temporary os.FileInfo) error {
	const (
		fileReadAttributes        = 0x80
		deleteAccess              = 0x10000
		objCaseInsensitive        = 0x40
		objDontReparse            = 0x1000
		fileSynchronousIONonalert = 0x20
		fileNonDirectoryFile      = 0x40
		fileOpenReparsePoint      = 0x200000
		fileRenameInformation     = 10

		statusObjectNameCollision = 0xc0000035
		statusNotImplemented      = 0xc0000002
		statusNotSupported        = 0xc00000bb
	)

	if err := initNtOpenFile.Find(); err != nil {
		return err
	}
	if err := initNtSetInformation.Find(); err != nil {
		return err
	}
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()

	leaf, err := syscall.UTF16FromString(name)
	if err != nil {
		return err
	}
	objectName := initUnicodeString{
		length:   uint16((len(leaf) - 1) * 2),
		capacity: uint16(len(leaf) * 2),
		buffer:   &leaf[0],
	}
	attributes := initObjectAttributes{
		length:        uint32(unsafe.Sizeof(initObjectAttributes{})),
		rootDirectory: syscall.Handle(parent.Fd()),
		objectName:    &objectName,
		attributes:    objCaseInsensitive | objDontReparse,
	}
	var handle syscall.Handle
	var ioStatus initIOStatusBlock
	status, _, _ := initNtOpenFile.Call(
		uintptr(unsafe.Pointer(&handle)), syscall.SYNCHRONIZE|deleteAccess|fileReadAttributes,
		uintptr(unsafe.Pointer(&attributes)), uintptr(unsafe.Pointer(&ioStatus)),
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		fileSynchronousIONonalert|fileNonDirectoryFile|fileOpenReparsePoint,
	)
	if status != 0 {
		return fmt.Errorf("NtOpenFile for state publication: NTSTATUS 0x%08x", uint32(status))
	}
	file := os.NewFile(uintptr(handle), name)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect temporary state: %w", err)
	}
	data := opened.Sys().(*syscall.Win32FileAttributeData)
	if data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		!opened.Mode().IsRegular() || !os.SameFile(temporary, opened) {
		return problem("E_STATE_INVALID", "temporary state changed before publication")
	}

	rename := initRenameInformation{
		rootDirectory:  attributes.rootDirectory,
		fileNameLength: uint32(len("state.json") * 2),
		fileName:       [len("state.json")]uint16{'s', 't', 'a', 't', 'e', '.', 'j', 's', 'o', 'n'},
	}
	status, _, _ = initNtSetInformation.Call(
		file.Fd(), uintptr(unsafe.Pointer(&ioStatus)), uintptr(unsafe.Pointer(&rename)),
		unsafe.Offsetof(rename.fileName)+uintptr(rename.fileNameLength), fileRenameInformation,
	)
	switch status := uint32(status); status {
	case 0:
		return nil
	case statusObjectNameCollision:
		return os.ErrExist
	case statusNotImplemented, statusNotSupported:
		return fmt.Errorf("NtSetInformationFile for state publication (NTSTATUS 0x%08x): %w", status, errors.ErrUnsupported)
	default:
		return fmt.Errorf("NtSetInformationFile for state publication: NTSTATUS 0x%08x", status)
	}
}
