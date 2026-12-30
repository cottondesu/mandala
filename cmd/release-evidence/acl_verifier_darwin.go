//go:build darwin && cgo

package main

/*
#include <errno.h>
#include <fcntl.h>
#include <string.h>
#include <sys/acl.h>
#include <sys/stat.h>

enum {
	aclSafe, aclReadError, aclUnknown, aclMutation, aclInheritance
};

static int is_directory(mode_t mode) { return S_ISDIR(mode); }

static int verify_directory_access(int fd, struct stat *info, int *read_error) {
	// Read mode, owner and ACL together. Separate queries could combine
	// permissions from different directory states.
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
		// An allow ACE must neither change the boundary nor make the new
		// directory or its files accessible through ACL inheritance.
		if ((ace.ace_flags & inheritance) != 0) {
			return aclInheritance;
		}
		if ((ace.ace_rights & write_rights) != 0) {
			return aclMutation;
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

var errACLVerifierUnavailable error

// Replaced by the failure test to exercise a real ACL read on a bad descriptor.
var inspectDarwinACL = readDarwinACL

func verifyAncestorACL(root *os.Root, expected os.FileInfo) error {
	// Open "." relative to the root that will be used for the next walk
	// step or Mkdir. Nothing is reopened by its published pathname.
	f, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("cannot open directory to verify macOS extended ACLs: %w", err)
	}
	defer f.Close()
	if _, err := inspectOutputParentFilesystem(f); err != nil {
		return fmt.Errorf("cannot verify macOS extended ACLs on this filesystem: %w", err)
	}
	return inspectDarwinACL(f, expected)
}

func readDarwinACL(f *os.File, expected os.FileInfo) error {
	var errno C.int
	var info C.struct_stat
	result := C.verify_directory_access(C.int(f.Fd()), &info, &errno)
	runtime.KeepAlive(f)
	switch result {
	case C.aclReadError:
		return fmt.Errorf("cannot read macOS extended ACL: %w", syscall.Errno(errno))
	case C.aclMutation:
		return errors.New("macOS extended ACL grants write or change permissions")
	case C.aclInheritance:
		return errors.New("macOS extended ACL includes an inheritable or inherited allow entry")
	case C.aclSafe:
	default:
		return errors.New("unknown macOS extended ACL form")
	}

	st, ok := expected.Sys().(*syscall.Stat_t)
	if !ok || info.st_dev != C.dev_t(st.Dev) || info.st_ino != C.ino_t(st.Ino) || C.is_directory(info.st_mode) == 0 {
		return errChangedWhileExamined
	}
	mode := os.FileMode(info.st_mode & 0o777)
	if info.st_mode&C.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	return ancestorTrusted(uint32(syscall.Geteuid()), uint32(info.st_uid), mode)
}
