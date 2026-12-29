package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// kernel32.dll, advapi32.dll and ntdll.dll are KnownDLLs already mapped in
// the process.
var (
	trustKernel32 = syscall.NewLazyDLL("kernel32.dll")
	trustAdvapi32 = syscall.NewLazyDLL("advapi32.dll")
	trustNTDLL    = syscall.NewLazyDLL("ntdll.dll")

	queryDosDeviceProc               = trustKernel32.NewProc("QueryDosDeviceW")
	getDriveTypeProc                 = trustKernel32.NewProc("GetDriveTypeW")
	getVolumeNameForMountPointProc   = trustKernel32.NewProc("GetVolumeNameForVolumeMountPointW")
	getFinalPathNameByHandleProc     = trustKernel32.NewProc("GetFinalPathNameByHandleW")
	getVolumePathsProc               = trustKernel32.NewProc("GetVolumePathNamesForVolumeNameW")
	getVolumeInformationByHandleProc = trustKernel32.NewProc("GetVolumeInformationByHandleW")
	getSecurityInfoProc              = trustAdvapi32.NewProc("GetSecurityInfo")
	getSecurityDescriptorControlProc = trustAdvapi32.NewProc("GetSecurityDescriptorControl")
	convertSecurityDescriptorProc    = trustAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	openThreadTokenProc              = trustAdvapi32.NewProc("OpenThreadToken")
	ntCreateFileProc                 = trustNTDLL.NewProc("NtCreateFile")
	rtlNtStatusToDosErrorProc        = trustNTDLL.NewProc("RtlNtStatusToDosError")
)

const (
	// Security descriptor control bits and the parts GetSecurityInfo reads.
	seFileObject             = 1
	ownerSecurityInformation = 0x1
	daclSecurityInformation  = 0x4
	seDACLPresent            = 0x4
	seDACLProtected          = 0x1000

	// Access control entry types and flags.
	accessAllowedAceType  = 0
	accessDeniedAceType   = 1
	objectInheritAce      = 0x1
	containerInheritAce   = 0x2
	noPropagateInheritAce = 0x4
	inheritOnlyAce        = 0x8
	inheritedAce          = 0x10
	knownAceFlags         = objectInheritAce | containerInheritAce | noPropagateInheritAce | inheritOnlyAce | inheritedAce
	maximumAllowedAccess  = 0x02000000
	genericReadAccess     = 0x80000000
	genericWriteAccess    = 0x40000000
	genericExecuteAccess  = 0x20000000
	genericAllAccess      = 0x10000000
	deleteAccess          = 0x10000
	readControlAccess     = 0x20000
	writeDACAccess        = 0x40000
	writeOwnerAccess      = 0x80000
	synchronizeAccess     = 0x100000
	fileReadData          = 0x1
	fileWriteData         = 0x2
	fileAppendData        = 0x4
	fileReadEA            = 0x8
	fileWriteEA           = 0x10
	fileExecute           = 0x20
	fileDeleteChild       = 0x40
	fileReadAttributes    = 0x80
	fileWriteAttributes   = 0x100
	standardRightsRead    = 0x20000
	fileGenericRead       = standardRightsRead | fileReadAttributes | fileReadEA | fileReadData | synchronizeAccess
	fileGenericWrite      = standardRightsRead | fileWriteAttributes | fileWriteEA | fileAppendData | fileWriteData | synchronizeAccess
	fileGenericExecute    = standardRightsRead | fileExecute | synchronizeAccess
	fileAllAccess         = 0x1F01FF

	// Rights that let a principal update what a directory is.
	ancestorUpdateRights = deleteAccess | writeDACAccess | writeOwnerAccess | fileDeleteChild | fileWriteAttributes | fileWriteEA
	projectUpdateRights  = ancestorUpdateRights | fileWriteData | fileAppendData
	stateUpdateRights    = deleteAccess | writeDACAccess | writeOwnerAccess | fileWriteData | fileAppendData | fileWriteAttributes | fileWriteEA

	// Trusted principals: the effective user, LocalSystem and Administrators;
	// TrustedInstaller additionally owns OS-managed ancestors.
	windowsLocalSystemSID      = "S-1-5-18"
	windowsAdministratorsSID   = "S-1-5-32-544"
	windowsTrustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	// A CREATOR OWNER entry resolves to the owner of the object it lands on,
	// and the owner is verified trusted before any entry is judged.
	windowsCreatorOwnerSID = "S-1-3-0"

	// Volume checks.
	driveFixed             = 3
	volumeNameGUID         = 0x1
	volumeGUIDLength       = len("00000000-0000-0000-0000-000000000000")
	fileNameOpened         = 0x8
	filePersistentACLs     = 0x8
	maximumPathUTF16       = 32768
	maximumVolumeNameUTF16 = 50
	volumeLabelUTF16       = 261
	harddiskVolumePrefix   = `\Device\HarddiskVolume`
	volumeGUIDPathPrefix   = `\\?\Volume{`
	errorNoToken           = syscall.Errno(1008)
	currentThreadPseudo    = ^uintptr(1)

	// Native creation.
	objCaseInsensitive        = 0x40
	objDontReparse            = 0x1000
	fileCreateDisposition     = 2
	fileCreatedInformation    = 2
	fileDirectoryFile         = 0x1
	fileNonDirectoryFile      = 0x40
	fileSynchronousNonalert   = 0x20
	fileOpenReparsePoint      = 0x200000
	fileAttributeNormal       = 0x80
	statusObjectNameCollision = 0xc0000035
)

// windowsACL is the ACL header; the entries follow it in memory.
type windowsACL struct {
	revision, reserved byte
	size, aceCount     uint16
	reserved2          uint16
}

type windowsAceHeader struct {
	aceType, aceFlags byte
	aceSize           uint16
}

// windowsSecurity is what GetSecurityInfo returned for one held handle. The
// owner and ACL point into the descriptor, which must stay allocated until
// the judgment is complete.
type windowsSecurity struct {
	descriptor syscall.Handle
	control    uint16
	owner      *syscall.SID
	dacl       *windowsACL
}

func (s *windowsSecurity) Close() {
	if s.descriptor != 0 {
		syscall.LocalFree(s.descriptor)
		s.descriptor = 0
	}
}

func readWindowsSecurity(handle syscall.Handle) (*windowsSecurity, error) {
	s := &windowsSecurity{}
	result, _, _ := getSecurityInfoProc.Call(
		uintptr(handle), seFileObject, ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&s.owner)), 0, uintptr(unsafe.Pointer(&s.dacl)), 0,
		uintptr(unsafe.Pointer(&s.descriptor)),
	)
	if result != 0 {
		return nil, fmt.Errorf("GetSecurityInfo: %w", syscall.Errno(result))
	}
	var revision uint32
	if ok, _, err := getSecurityDescriptorControlProc.Call(
		uintptr(s.descriptor), uintptr(unsafe.Pointer(&s.control)), uintptr(unsafe.Pointer(&revision)),
	); ok == 0 {
		s.Close()
		return nil, fmt.Errorf("GetSecurityDescriptorControl: %w", err)
	}
	return s, nil
}

// eachACE visits the entries of the access list in order. An entry of a type
// the judgment does not know is refused rather than skipped.
func (s *windowsSecurity) eachACE(visit func(aceType, aceFlags byte, mask uint32, sid *syscall.SID) error) error {
	if s.dacl == nil || s.dacl.aceCount == 0 {
		return nil
	}
	base := unsafe.Pointer(s.dacl)
	offset := unsafe.Sizeof(windowsACL{})
	for i := uint16(0); i < s.dacl.aceCount; i++ {
		if offset+unsafe.Sizeof(windowsAceHeader{}) > uintptr(s.dacl.size) {
			return errors.New("its access list has an unknown form")
		}
		header := (*windowsAceHeader)(unsafe.Add(base, offset))
		if header.aceSize < 8 || offset+uintptr(header.aceSize) > uintptr(s.dacl.size) {
			return errors.New("its access list has an unknown form")
		}
		if header.aceType != accessAllowedAceType && header.aceType != accessDeniedAceType {
			return fmt.Errorf("its access list has an unknown entry type %d", header.aceType)
		}
		if uintptr(header.aceSize) < 16 || 8+8+4*uintptr(*(*byte)(unsafe.Add(base, offset+9))) > uintptr(header.aceSize) {
			return errors.New("its access list has an unknown entry form")
		}
		mask := *(*uint32)(unsafe.Add(base, offset+4))
		sid := (*syscall.SID)(unsafe.Add(base, offset+8))
		if err := visit(header.aceType, header.aceFlags, mask, sid); err != nil {
			return err
		}
		offset += uintptr(header.aceSize)
	}
	return nil
}

// effectiveWindowsSID returns the principal under which the current thread
// operates. An impersonation token is local to the thread that owns it.
func effectiveWindowsSID() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var token syscall.Token
	ok, _, err := openThreadTokenProc.Call(currentThreadPseudo, syscall.TOKEN_QUERY, 1, uintptr(unsafe.Pointer(&token)))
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
		return "", err
	}
	return user.User.Sid.String()
}

// sidText is the string form of a SID, or empty when it cannot be read; an
// unreadable SID is never trusted.
func sidText(sid *syscall.SID) string {
	if sid == nil {
		return ""
	}
	text, err := sid.String()
	if err != nil {
		return ""
	}
	return text
}

// expandDirectoryAccess maps the generic rights of an entry as Windows maps
// them for a directory, and treats MAXIMUM_ALLOWED as every right.
func expandDirectoryAccess(mask uint32) uint32 {
	expanded := mask &^ (genericReadAccess | genericWriteAccess | genericExecuteAccess | genericAllAccess | maximumAllowedAccess)
	if mask&genericReadAccess != 0 {
		expanded |= fileGenericRead
	}
	if mask&genericWriteAccess != 0 {
		expanded |= fileGenericWrite
	}
	if mask&genericExecuteAccess != 0 {
		expanded |= fileGenericExecute
	}
	if mask&(genericAllAccess|maximumAllowedAccess) != 0 {
		expanded |= fileAllAccess
	}
	return expanded
}

func trustedSID(sid string, role trustRole, own string) bool {
	switch sid {
	case own, windowsLocalSystemSID, windowsAdministratorsSID, windowsCreatorOwnerSID:
		return true
	}
	return (role == trustAncestor || role == trustAnchor) && sid == windowsTrustedInstallerSID
}

// verifyDirectoryTrust verifies a directory through the handle an operational
// root holds on it: the volume it is on, its owner, and the access entries in
// effect for the role. Deny entries never offset an allow entry, inherit-only
// entries do not protect the directory itself, and every unknown form is
// refused.
func verifyDirectoryTrust(f *os.File, path string, role trustRole) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot inspect it: %w", err)
	}
	if !windowsIsRealDirectory(info) {
		return errors.New("it is a reparse point or not a directory")
	}
	if err := verifyWindowsVolume(f, path); err != nil {
		return err
	}
	return verifyWindowsProtection(syscall.Handle(f.Fd()), role)
}

func windowsIsRealDirectory(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && info.IsDir() && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func verifyWindowsProtection(handle syscall.Handle, role trustRole) error {
	own, err := effectiveWindowsSID()
	if err != nil {
		return fmt.Errorf("cannot determine the effective user: %w", err)
	}
	s, err := readWindowsSecurity(handle)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.dacl == nil || s.control&seDACLPresent == 0 {
		// A NULL or absent access list grants everyone everything.
		return errors.New("it has no access list")
	}
	owner := sidText(s.owner)
	if owner == "" || owner == windowsCreatorOwnerSID {
		return errors.New("its owner cannot be read")
	}
	if role == trustAnchor && owner != windowsLocalSystemSID && owner != windowsAdministratorsSID && owner != windowsTrustedInstallerSID {
		return fmt.Errorf("the drive root is owned by %s, not by a trusted system principal", owner)
	}
	if !trustedSID(owner, role, own) || (role != trustAncestor && role != trustAnchor && owner != own) {
		return fmt.Errorf("it is owned by %s, not by this user or a trusted administrator", owner)
	}
	forbidden := uint32(ancestorUpdateRights)
	switch role {
	case trustProject:
		forbidden = projectUpdateRights
	case trustBoundary:
		forbidden = fileAllAccess
	}
	return s.eachACE(func(aceType, aceFlags byte, mask uint32, sid *syscall.SID) error {
		if aceFlags&^knownAceFlags != 0 {
			return fmt.Errorf("its access list has an entry with unknown flags 0x%x", aceFlags)
		}
		if aceType == accessDeniedAceType {
			return nil
		}
		if role != trustBoundary && aceFlags&inheritOnlyAce != 0 {
			return nil
		}
		entry := sidText(sid)
		if entry != "" && trustedSID(entry, role, own) {
			return nil
		}
		if role == trustBoundary {
			return fmt.Errorf("its access list lets %s access it", entry)
		}
		if expandDirectoryAccess(mask)&forbidden != 0 {
			return fmt.Errorf("its access list lets %s update it", entry)
		}
		return nil
	})
}

// verifyStateTrust verifies state.json through the handle it was read by:
// a regular file with a single link, owned by the effective user, that no
// other principal can write.
func verifyStateTrust(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot inspect it: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("it is not a regular file")
	}
	var data syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &data); err != nil {
		return fmt.Errorf("cannot inspect its links: %w", err)
	}
	if data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("it is a reparse point")
	}
	if data.NumberOfLinks != 1 {
		return fmt.Errorf("it has %d hard links", data.NumberOfLinks)
	}
	if err := verifyWindowsStateProtection(syscall.Handle(f.Fd())); err != nil {
		return err
	}
	return nil
}

func verifyWindowsStateProtection(handle syscall.Handle) error {
	own, err := effectiveWindowsSID()
	if err != nil {
		return fmt.Errorf("cannot determine the effective user: %w", err)
	}
	s, err := readWindowsSecurity(handle)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.dacl == nil || s.control&seDACLPresent == 0 {
		return errors.New("it has no access list")
	}
	if sidText(s.owner) != own {
		return errors.New("it is not owned by this user")
	}
	return s.eachACE(func(aceType, aceFlags byte, mask uint32, sid *syscall.SID) error {
		if aceFlags&^knownAceFlags != 0 {
			return fmt.Errorf("its access list has an entry with unknown flags 0x%x", aceFlags)
		}
		if aceType == accessDeniedAceType || aceFlags&inheritOnlyAce != 0 {
			return nil
		}
		entry := sidText(sid)
		if entry != "" && trustedSID(entry, trustBoundary, own) {
			return nil
		}
		if expandDirectoryAccess(mask)&stateUpdateRights != 0 {
			return fmt.Errorf("its access list lets %s write it", entry)
		}
		return nil
	})
}

// verifyWindowsVolume proves, through the held handle and the OS, that the
// directory is on the fixed local NTFS drive its path names: the drive letter
// must resolve to a physical volume (not a substitution, network mapping or
// RAM disk), the handle must be on that drive letter's volume, and that
// volume must be NTFS keeping persistent ACLs.
func verifyWindowsVolume(f *os.File, path string) error {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return errors.New("only fully qualified local drive paths such as C:\\path are supported; UNC and device paths are not")
	}
	driveRoot := volume + `\`
	name, flags, err := volumeInformation(syscall.Handle(f.Fd()))
	if err != nil {
		return err
	}
	if name != "NTFS" || flags&filePersistentACLs == 0 {
		return fmt.Errorf("its volume is %s; only local NTFS is supported", name)
	}
	target, err := queryDosDevice(volume)
	if err != nil {
		return fmt.Errorf("cannot resolve drive %s: %w", volume, err)
	}
	if !strings.HasPrefix(target, harddiskVolumePrefix) {
		return fmt.Errorf("drive %s is a substituted, network or virtual mapping, not a local volume", volume)
	}
	if kind, _, _ := getDriveTypeProc.Call(uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(driveRoot)))); kind != driveFixed {
		return fmt.Errorf("drive %s is not a fixed local drive", volume)
	}
	opened, err := finalPathName(syscall.Handle(f.Fd()), fileNameOpened)
	if err != nil {
		return err
	}
	opened = strings.TrimPrefix(opened, `\\?\`)
	if !strings.EqualFold(filepath.VolumeName(opened), volume) {
		return fmt.Errorf("it is on volume %q of the path, not on drive %s", filepath.VolumeName(opened), volume)
	}
	guid, err := finalPathName(syscall.Handle(f.Fd()), volumeNameGUID|fileNameOpened)
	if err != nil {
		return err
	}
	end := strings.LastIndex(guid, "}")
	if !strings.HasPrefix(guid, volumeGUIDPathPrefix) || end != len(volumeGUIDPathPrefix)+volumeGUIDLength {
		return errors.New("the volume holding it cannot be identified")
	}
	handleVolumeRoot := guid[:end+1] + `\`
	mounted, err := volumeNameForMountPoint(driveRoot)
	if err != nil {
		return err
	}
	if !strings.EqualFold(mounted, handleVolumeRoot) {
		return fmt.Errorf("drive %s is mounted on %s, not on the volume holding it", volume, handleVolumeRoot)
	}
	return nil
}

func queryDosDevice(device string) (string, error) {
	buffer := make([]uint16, 1024)
	n, _, err := queryDosDeviceProc.Call(
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(device))),
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)),
	)
	if n == 0 {
		return "", err
	}
	return syscall.UTF16ToString(buffer[:n]), nil
}

func volumeInformation(handle syscall.Handle) (string, uint32, error) {
	label := make([]uint16, volumeLabelUTF16)
	fsName := make([]uint16, maximumVolumeNameUTF16)
	var serial, component uint32
	var flags uint32
	ok, _, err := getVolumeInformationByHandleProc.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)),
		uintptr(unsafe.Pointer(&serial)), uintptr(unsafe.Pointer(&component)), uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&fsName[0])), uintptr(len(fsName)),
	)
	if ok == 0 {
		return "", 0, fmt.Errorf("cannot identify its volume: %w", err)
	}
	return syscall.UTF16ToString(fsName), flags, nil
}

func finalPathName(handle syscall.Handle, flags uint32) (string, error) {
	buffer := make([]uint16, maximumPathUTF16)
	n, _, err := getFinalPathNameByHandleProc.Call(
		uintptr(handle), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), uintptr(flags),
	)
	if n == 0 || n >= uintptr(len(buffer)) {
		return "", fmt.Errorf("cannot resolve its final path: %w", err)
	}
	return syscall.UTF16ToString(buffer[:n]), nil
}

func volumeNameForMountPoint(mountPoint string) (string, error) {
	buffer := make([]uint16, maximumVolumeNameUTF16)
	ok, _, err := getVolumeNameForMountPointProc.Call(
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(mountPoint))),
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)),
	)
	if ok == 0 {
		return "", fmt.Errorf("cannot resolve the mounted volume of %s: %w", mountPoint, err)
	}
	return syscall.UTF16ToString(buffer), nil
}

// windowsSecurityDescriptor converts SDDL to a self-relative descriptor the
// caller frees with LocalFree.
func windowsSecurityDescriptor(sddl string) (syscall.Handle, error) {
	text, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return 0, err
	}
	var descriptor syscall.Handle
	ok, _, err := convertSecurityDescriptorProc.Call(
		uintptr(unsafe.Pointer(text)), 1, uintptr(unsafe.Pointer(&descriptor)), 0,
	)
	if ok == 0 {
		return 0, fmt.Errorf("decode Windows security descriptor: %w", err)
	}
	return descriptor, nil
}

type trustUnicodeString struct {
	length, capacity uint16
	buffer           *uint16
}

type trustObjectAttributes struct {
	length        uint32
	rootDirectory syscall.Handle
	objectName    *trustUnicodeString
	attributes    uint32
	security      uintptr
	qos           uintptr
}

type trustIOStatusBlock struct {
	status, information uintptr
}

// ntCreateRelative creates one entry, exclusively, relative to the held
// parent handle and with the given protection, refusing to traverse a
// reparse point. The returned file wraps the handle the kernel created the
// entry by.
func ntCreateRelative(parent *os.File, leaf string, descriptor syscall.Handle, directory bool, access uint32) (*os.File, error) {
	name, err := syscall.UTF16FromString(leaf)
	if err != nil {
		return nil, err
	}
	objectName := trustUnicodeString{
		length:   uint16((len(name) - 1) * 2),
		capacity: uint16(len(name) * 2),
		buffer:   &name[0],
	}
	attributes := trustObjectAttributes{
		rootDirectory: syscall.Handle(parent.Fd()),
		objectName:    &objectName,
		attributes:    objCaseInsensitive | objDontReparse,
		security:      uintptr(descriptor),
	}
	attributes.length = uint32(unsafe.Sizeof(attributes))
	options := uint32(fileSynchronousNonalert | fileOpenReparsePoint)
	if directory {
		options |= fileDirectoryFile
	} else {
		options |= fileNonDirectoryFile
	}
	var handle syscall.Handle
	var ioStatus trustIOStatusBlock
	status, _, _ := ntCreateFileProc.Call(
		uintptr(unsafe.Pointer(&handle)), uintptr(access),
		uintptr(unsafe.Pointer(&attributes)), uintptr(unsafe.Pointer(&ioStatus)), 0,
		fileAttributeNormal, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		fileCreateDisposition, uintptr(options), 0, 0,
	)
	runtime.KeepAlive(parent)
	if uint32(status) == statusObjectNameCollision {
		return nil, os.ErrExist
	}
	if uint32(status) != 0 {
		dos, _, _ := rtlNtStatusToDosErrorProc.Call(status)
		return nil, fmt.Errorf("NtCreateFile: %w", syscall.Errno(dos))
	}
	if handle == 0 || handle == syscall.InvalidHandle {
		return nil, errors.New("NtCreateFile returned no creation handle")
	}
	if ioStatus.information != fileCreatedInformation {
		syscall.CloseHandle(handle)
		return nil, errors.New("NtCreateFile: the entry already existed")
	}
	return os.NewFile(uintptr(handle), leaf), nil
}

// protectedSDDL is the protection of the state directory and of the state
// file: owned by the effective user, protected from inheritance, granting
// only the user, LocalSystem and Administrators.
func protectedSDDL(own string, inherit bool) string {
	flags := ""
	if inherit {
		flags = "OICI"
	}
	return "O:" + own + "D:P(A;" + flags + ";FA;;;" + own + ")(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;BA)"
}

// createWindowsBoundary creates the state directory exclusively, relative to
// the held project directory, with a protected access list granting only the
// effective user, LocalSystem and Administrators. The directory is verified
// through the creation handle, which is returned so that the state root
// acquired later can be compared with it.
func createWindowsBoundary(parent *os.Root) (*os.File, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	own, err := effectiveWindowsSID()
	if err != nil {
		return nil, fmt.Errorf("cannot determine the effective user: %w", err)
	}
	descriptor, err := windowsSecurityDescriptor(protectedSDDL(own, true))
	if err != nil {
		return nil, err
	}
	defer syscall.LocalFree(descriptor)
	handle, err := parent.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	created, err := ntCreateRelative(handle, ".mandala", descriptor, true, fileGenericRead)
	if err != nil {
		return nil, err
	}
	if err := acceptWindowsBoundary(created); err != nil {
		created.Close()
		return nil, err
	}
	return created, nil
}

// acceptWindowsBoundary verifies the directory just created through the
// creation handle: owned by the user, protected, and granting nobody else.
func acceptWindowsBoundary(created *os.File) error {
	handle := syscall.Handle(created.Fd())
	s, err := readWindowsSecurity(handle)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.control&seDACLProtected == 0 || s.dacl == nil || s.dacl.aceCount != 3 {
		return errors.New("the new state directory is not protected as created")
	}
	return verifyWindowsProtection(handle, trustBoundary)
}

// createWindowsTemporaryState creates the temporary state file with an
// explicit owner and protection, so that the published state.json is owned by
// the effective user even when the process token's default owner is a group.
func createWindowsTemporaryState(dir *os.Root, name string) (*os.File, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	own, err := effectiveWindowsSID()
	if err != nil {
		return nil, fmt.Errorf("cannot determine the effective user: %w", err)
	}
	descriptor, err := windowsSecurityDescriptor(protectedSDDL(own, false))
	if err != nil {
		return nil, err
	}
	defer syscall.LocalFree(descriptor)
	handle, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	return ntCreateRelative(handle, name, descriptor, false, fileGenericWrite|fileReadAttributes)
}

// Use the long spelling of the object reached by the protected walk. The
// caller compares the identity again before using this name for operations.
func windowsObservedDirectoryName(root *os.Root, path string) (string, error) {
	file, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer file.Close()
	const fileNameNormalized = 0
	name, err := finalPathName(syscall.Handle(file.Fd()), fileNameNormalized)
	if err != nil {
		return "", err
	}
	name = strings.TrimPrefix(name, `\\?\`)
	if !filepath.IsAbs(name) || !strings.EqualFold(filepath.VolumeName(name), filepath.VolumeName(path)) {
		return "", errSelectionChanged
	}
	return name, nil
}

func init() {
	observedDirectoryName = windowsObservedDirectoryName
	createTemporaryState = createWindowsTemporaryState
	createBoundary = createWindowsBoundary
	validateProjectStart = validateWindowsProjectStart
	isProjectPathReparsePoint = func(info os.FileInfo) bool {
		data, ok := info.Sys().(*syscall.Win32FileAttributeData)
		return !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
	}
}

// validateWindowsProjectStart applies the Windows selection contract at the
// command boundary: only an explicit, fully qualified local drive path is
// accepted; the working directory and relative paths are refused until their
// protection can be proven. A programmatic start given to Run by its caller
// is an explicit path like --project and must meet the same form; the
// directory of the process never selects a project on Windows.
func validateWindowsProjectStart(start projectStart, project string) error {
	if start.processCWD && project == "" {
		return problem("E_STATE_INVALID", "selecting a project from the working directory is not supported on Windows; pass --project C:\\path\\to\\project")
	}
	path, flag := project, "--project"
	if !start.processCWD {
		// Internal callers supply an explicit base. Never use the process
		// working directory to construct a Windows project path.
		baseVolume := filepath.VolumeName(start.path)
		if filepath.IsAbs(start.path) && len(baseVolume) == 2 && baseVolume[1] == ':' && filepath.VolumeName(project) == "" {
			path, flag = projectPath(start.path, project), "project start"
			if project == "" {
				path = start.path
			}
		}
	}
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(volume) != 2 || volume[1] != ':' {
		return problem("E_STATE_INVALID", "%s %q must be a fully qualified local drive path such as C:\\path\\to\\project on Windows", flag, path)
	}
	return nil
}
