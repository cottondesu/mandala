//go:build darwin && cgo

package mandala

/*
#include <errno.h>
#include <fcntl.h>
#include <string.h>
#include <sys/acl.h>
#include <sys/stat.h>

enum {
	aclSafe, aclReadError, aclUnknown, aclMutation, aclInheritance, aclAllowEntry
};

// verify_held_access reads the mode, owner and ACL of the object held by fd
// together, and judges every allow entry: none may grant write or change
// rights, none may carry inheritance flags, and when refuse_allow is set no
// allow entry is admitted at all (the state directory denies every other
// principal access, so its owner's mode bits are the whole rule).
static int verify_held_access(int fd, struct stat *info, int refuse_allow, int *read_error) {
	// Separate queries could combine permissions from different states.
	filesec_t security = filesec_init();
	if (security == NULL) {
		*read_error = errno;
		return aclReadError;
	}
	if (fstatx_np(fd, info, security) != 0) {
		*read_error = errno;
		filesec_free(security);
		return aclReadError;
	}
	acl_t acl = NULL;
	int retrieved = filesec_get_property(security, FILESEC_ACL, &acl);
	int retrieval_error = errno;
	filesec_free(security);
	if (retrieved != 0) {
		// FILESEC_ACL is absent when the held object has no extended ACL.
		*read_error = retrieval_error;
		return retrieval_error == ENOENT ? aclSafe : aclReadError;
	}
	if (acl == NULL || acl == _FILESEC_REMOVE_ACL) {
		return aclUnknown;
	}

	// Use the SDK's native external representation so unknown rights and
	// flags cannot disappear through enumeration of only known constants.
	union {
		struct kauth_filesec header;
		unsigned char bytes[KAUTH_FILESEC_SIZE(ACL_MAX_ENTRIES)];
	} snapshot;
	ssize_t len = acl_copy_ext_native(snapshot.bytes, acl, sizeof(snapshot.bytes));
	int copy_error = errno;
	int freed = acl_free(acl);
	if (len < 0 || freed != 0) {
		*read_error = len < 0 ? copy_error : errno;
		return aclReadError;
	}
	if (len < KAUTH_FILESEC_SIZE(0) ||
	    snapshot.header.fsec_magic != KAUTH_FILESEC_MAGIC ||
	    (snapshot.header.fsec_flags & ~(KAUTH_FILESEC_FLAGS_PRIVATE |
	        KAUTH_FILESEC_DEFER_INHERIT | KAUTH_FILESEC_NO_INHERIT)) != 0) {
		return aclUnknown;
	}
	unsigned int count = snapshot.header.fsec_entrycount;
	if (count > ACL_MAX_ENTRIES || len != KAUTH_FILESEC_SIZE(count)) {
		return aclUnknown;
	}

	const unsigned int read_rights = ACL_LIST_DIRECTORY | ACL_SEARCH |
	    ACL_READ_ATTRIBUTES | ACL_READ_EXTATTRIBUTES | ACL_READ_SECURITY | ACL_SYNCHRONIZE;
	const unsigned int write_rights = ACL_ADD_FILE | ACL_ADD_SUBDIRECTORY |
	    ACL_DELETE | ACL_DELETE_CHILD | ACL_WRITE_ATTRIBUTES |
	    ACL_WRITE_EXTATTRIBUTES | ACL_WRITE_SECURITY | ACL_CHANGE_OWNER;
	const unsigned int inheritance = KAUTH_ACE_INHERITED | KAUTH_ACE_INHERIT_CONTROL_FLAGS;
	for (unsigned int i = 0; i < count; i++) {
		struct kauth_ace ace;
		memcpy(&ace, snapshot.bytes + KAUTH_FILESEC_SIZE(i), sizeof(ace));
		unsigned int kind = ace.ace_flags & KAUTH_ACE_KINDMASK;
		if ((ace.ace_flags & ~(KAUTH_ACE_KINDMASK | inheritance)) != 0 ||
		    (ace.ace_rights & ~(read_rights | write_rights)) != 0 ||
		    (kind != KAUTH_ACE_PERMIT && kind != KAUTH_ACE_DENY)) {
			return aclUnknown;
		}
		if (kind == KAUTH_ACE_DENY) {
			continue;
		}
		// An allow ACE must neither change the directory nor make its
		// children accessible through ACL inheritance.
		if ((ace.ace_flags & inheritance) != 0) {
			return aclInheritance;
		}
		if ((ace.ace_rights & write_rights) != 0) {
			return aclMutation;
		}
		if (refuse_allow) {
			return aclAllowEntry;
		}
	}
	return aclSafe;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
)

const (
	darwinMntLocal           = 0x1000
	darwinMntIgnoreOwnership = 0x200000
)

// verifyHeldFilesystem identifies the volume holding the opened directory
// through fstatfs on that descriptor. Only a local APFS volume that enforces
// ownership is accepted; every other volume, including network mounts, is
// refused.
func verifyHeldFilesystem(f *os.File) error {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
		return fmt.Errorf("cannot identify its filesystem: %w", err)
	}
	name := darwinFilesystemName(st.Fstypename)
	if name != "apfs" {
		return fmt.Errorf("filesystem %q is outside the supported local filesystems; only APFS is supported", name)
	}
	if st.Flags&darwinMntLocal == 0 {
		return errors.New("it is not on a local volume")
	}
	if st.Flags&darwinMntIgnoreOwnership != 0 {
		return errors.New("its volume ignores file ownership")
	}
	return nil
}

func darwinFilesystemName(name [16]int8) string {
	text := make([]byte, 0, len(name))
	for _, c := range name {
		if c == 0 {
			break
		}
		text = append(text, byte(c))
	}
	return string(text)
}

// verifyHeldACL judges the extended ACL of the held directory through its
// descriptor, as the release-evidence collector does for its output parents.
func verifyHeldACL(f *os.File, info os.FileInfo, role trustRole) error {
	return verifyDarwinACL(f, info, role == trustBoundary)
}

func verifyStateACL(f *os.File, info os.FileInfo) error {
	if err := verifyDarwinACL(f, info, false); err != nil {
		return untrustedState(err)
	}
	return nil
}

func verifyDarwinACL(f *os.File, info os.FileInfo, refuseAllow bool) error {
	var errno C.int
	var examined C.struct_stat
	result := C.verify_held_access(C.int(f.Fd()), &examined, C.int(boolToInt(refuseAllow)), &errno)
	runtime.KeepAlive(f)
	switch result {
	case C.aclReadError:
		return fmt.Errorf("cannot read its macOS extended ACL: %w", syscall.Errno(errno))
	case C.aclMutation:
		return errors.New("its macOS extended ACL grants write or change permissions")
	case C.aclInheritance:
		return errors.New("its macOS extended ACL includes an inheritable or inherited allow entry")
	case C.aclAllowEntry:
		return errors.New("its macOS extended ACL names another principal")
	case C.aclSafe:
	default:
		return errors.New("its macOS extended ACL has an unknown form")
	}
	// The judgment above is about the object the handle held at that moment;
	// it must be the object whose owner and mode were verified.
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(examined.st_dev) != uint64(st.Dev) || uint64(examined.st_ino) != uint64(st.Ino) {
		return errors.New("it changed while its ACL was verified")
	}
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
