//go:build linux

package mandala

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// verifyHeldFilesystem identifies the volume holding the opened directory
// through fstatfs on that descriptor. Only the local filesystems the design
// allows, whose POSIX ACLs and ownership are verifiable, are accepted; tmpfs,
// overlay, network and FUSE filesystems are refused.
func verifyHeldFilesystem(f *os.File) error {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
		return fmt.Errorf("cannot identify its filesystem: %w", err)
	}
	switch magic := uint64(st.Type); magic {
	case 0xEF53, 0x58465342, 0x9123683E: // ext4 (ext2/3), XFS, Btrfs
		return nil
	default:
		return fmt.Errorf("filesystem type 0x%X is outside the supported local filesystems (ext4, XFS, Btrfs)", magic)
	}
}

const (
	posixACLXattrVersion = 0x0002

	posixACLUserObj  = 0x01
	posixACLUser     = 0x02
	posixACLGroupObj = 0x04
	posixACLGroup    = 0x08
	posixACLMask     = 0x10
	posixACLOther    = 0x20

	posixACLWrite = 0x02
)

var (
	posixACLXattr, _        = syscall.BytePtrFromString("system.posix_acl_access")
	posixDefaultACLXattr, _ = syscall.BytePtrFromString("system.posix_acl_default")
)

func init() {
	verifyBoundaryCreation = verifyLinuxBoundaryCreation
}

func verifyLinuxBoundaryCreation(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return untrustedDirectory(root.Name(), trustProject, err)
	}
	defer f.Close()
	data, err := readPosixACL(int(f.Fd()), posixDefaultACLXattr)
	if err == nil {
		err = verifyPosixACL(data, true)
	}
	if err != nil {
		return untrustedDirectory(root.Name(), trustProject, fmt.Errorf("cannot use its default ACL: %w", err))
	}
	return nil
}

// verifyHeldACL reads the POSIX access ACL of the held directory through
// fgetxattr on its descriptor. The owner, group and mask entries are the mode
// bits already checked; a named user or group entry must not grant write
// access, and the state directory admits no named entry at all.
func verifyHeldACL(f *os.File, info os.FileInfo, role trustRole) error {
	data, err := readPosixACL(int(f.Fd()), posixACLXattr)
	if err != nil {
		return fmt.Errorf("cannot read its POSIX ACL: %w", err)
	}
	return verifyPosixACL(data, role == trustBoundary)
}

func verifyStateACL(f *os.File, info os.FileInfo) error {
	data, err := readPosixACL(int(f.Fd()), posixACLXattr)
	if err != nil {
		return fmt.Errorf("cannot read its POSIX ACL: %w", err)
	}
	return verifyPosixACL(data, false)
}

// fgetxattr is not exported by the syscall package; the number is available
// for every Linux architecture.
func fgetxattr(fd int, name *byte, buf []byte) (int, error) {
	var ptr unsafe.Pointer
	if len(buf) > 0 {
		ptr = unsafe.Pointer(&buf[0])
	}
	n, _, errno := syscall.Syscall6(syscall.SYS_FGETXATTR, uintptr(fd), uintptr(unsafe.Pointer(name)), uintptr(ptr), uintptr(len(buf)), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}

// readPosixACL returns nil when the object has no extended ACL (ENODATA).
func readPosixACL(fd int, attribute *byte) ([]byte, error) {
	size, err := fgetxattr(fd, attribute, nil)
	if err != nil {
		if err == syscall.ENODATA {
			return nil, nil
		}
		return nil, err
	}
	if size == 0 {
		return nil, errors.New("the ACL is empty")
	}
	buf := make([]byte, size)
	n, err := fgetxattr(fd, attribute, buf)
	if err != nil {
		if err == syscall.ENODATA {
			return nil, nil
		}
		return nil, err
	}
	return buf[:n], nil
}

func verifyPosixACL(data []byte, admitNoNamedEntry bool) error {
	if len(data) == 0 {
		return nil
	}
	// Header: version (4 bytes), then 8-byte entries of tag, permission and
	// identifier, all encoded in little-endian order.
	if len(data) < 4 || (len(data)-4)%8 != 0 || binary.LittleEndian.Uint32(data) != posixACLXattrVersion {
		return errors.New("its POSIX ACL has an unknown form")
	}
	var mask uint16
	var hasMask, hasNamedEntry, namedWrite bool
	for offset := 4; offset < len(data); offset += 8 {
		entry := data[offset : offset+8]
		tag := binary.LittleEndian.Uint16(entry)
		permission := binary.LittleEndian.Uint16(entry[2:])
		if permission&^uint16(7) != 0 {
			return errors.New("its POSIX ACL has unknown permissions")
		}
		switch tag {
		case posixACLUser, posixACLGroup:
			if admitNoNamedEntry {
				return errors.New("its POSIX ACL names another principal")
			}
			hasNamedEntry = true
			namedWrite = namedWrite || permission&posixACLWrite != 0
		case posixACLMask:
			if hasMask {
				return errors.New("its POSIX ACL has more than one mask")
			}
			mask, hasMask = permission, true
		case posixACLUserObj, posixACLGroupObj, posixACLOther:
			// Reflected in the mode bits.
		default:
			return fmt.Errorf("its POSIX ACL has an unknown entry type %d", tag)
		}
	}
	if hasNamedEntry && !hasMask {
		return errors.New("its POSIX ACL has named entries without a mask")
	}
	if namedWrite && mask&posixACLWrite != 0 {
		return errors.New("its POSIX ACL lets another principal write it")
	}
	return nil
}
