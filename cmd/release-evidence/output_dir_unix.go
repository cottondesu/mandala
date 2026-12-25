//go:build unix

package main

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// establishmentTrust applies the Unix owner, mode and sticky-directory rules,
// and the platform ACL rule before creating anything on a supported volume.
func establishmentTrust(o *outputDir, repoRoot string, hooks outputSetupHooks) error {
	if err := o.prepareParent(repoRoot, func(root *os.Root, info os.FileInfo) error {
		if err := checkOutputAncestor(info); err != nil {
			return err
		}
		return verifyAncestorACL(root, info)
	}); err != nil {
		return err
	}
	if err := o.requireSupportedFilesystem(); err != nil {
		return err
	}
	if err := o.mkdirObservedChild(hooks); err != nil {
		return err
	}
	if err := checkOutputChild(o.childID); err != nil {
		return o.privateDirectoryError(err)
	}
	o.establishmentVerified = true
	return nil
}

func checkOutputAncestor(fi os.FileInfo) error {
	uid, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("owner is not reported by the file system")
	}
	return ancestorTrusted(uint32(syscall.Geteuid()), uid, fi.Mode())
}

func checkOutputChild(fi os.FileInfo) error {
	uid, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("owner is not reported by the file system")
	}
	return childPrivate(uint32(syscall.Geteuid()), uid, fi.Mode())
}

func fileOwnerUID(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// ancestorTrusted is the Unix rule for every level of the output parent
// chain: the owner is root or the effective user, and the directory is not
// writable by group or others unless it is sticky. A sticky directory is
// trusted only with such an owner.
func ancestorTrusted(euid, uid uint32, mode fs.FileMode) error {
	if uid != 0 && uid != euid {
		return fmt.Errorf("owner uid %d is neither root nor the effective user (uid %d)", uid, euid)
	}
	if mode.Perm()&0o022 != 0 && mode&fs.ModeSticky == 0 {
		return fmt.Errorf("writable by group or others and not sticky (mode %04o)", mode.Perm())
	}
	return nil
}

// childPrivate is the secondary Unix rule for the opened evidence directory:
// owned by the effective user and with no permission bits for group or
// others. It is secondary because the directory was created by this run below
// a trusted parent.
func childPrivate(euid, uid uint32, mode fs.FileMode) error {
	if uid != euid {
		return fmt.Errorf("owner uid %d is not the effective user (uid %d)", uid, euid)
	}
	if mode.Perm()&0o077 != 0 {
		return fmt.Errorf("permissions for group or others are set (mode %04o)", mode.Perm())
	}
	return nil
}

// splitOutputParent splits a resolved directory path into its anchor, the
// root of the file tree, and the components below it.
func splitOutputParent(path string) (anchor, rest string, err error) {
	if !strings.HasPrefix(path, "/") {
		return "", "", errUnsupportedPathForm
	}
	return "/", strings.TrimPrefix(path, "/"), nil
}
