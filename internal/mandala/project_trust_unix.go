//go:build linux || (darwin && cgo)

package mandala

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// verifyDirectoryTrust verifies a directory through the handle an operational
// root holds on it. Linux and macOS share the owner and mode rules of the
// design's permission table; the file system and the ACL are verified through
// the same handle by the platform code. Lexical or final-symlink agreement on
// a path is never used as proof.
func verifyDirectoryTrust(f *os.File, path string, role trustRole) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot inspect it: %w", err)
	}
	if !info.IsDir() {
		return errors.New("it is not a directory")
	}
	if err := verifyHeldFilesystem(f); err != nil {
		return err
	}
	if err := verifyUnixOwnership(info, role); err != nil {
		return err
	}
	return verifyHeldACL(f, info, role)
}

// verifyUnixOwnership applies the owner and mode column of the permission
// table: an ancestor may be owned by root or the effective user and must not
// let other users update it; the project root belongs to the effective user
// and must not let other users replace its entries; the state directory
// belongs to the effective user and denies every other user access.
func verifyUnixOwnership(info os.FileInfo, role trustRole) error {
	uid, err := fileOwnerUID(info)
	if err != nil {
		return err
	}
	euid := os.Geteuid()
	perm := info.Mode().Perm()
	switch role {
	case trustAnchor, trustAncestor:
		if role == trustAnchor && uid != 0 {
			return fmt.Errorf("the filesystem anchor is owned by user %d, not by root", uid)
		}
		if uid != 0 && uid != euid {
			return fmt.Errorf("it is owned by user %d, not by root or the effective user", uid)
		}
		if perm&0o022 != 0 {
			return fmt.Errorf("its mode %04o lets other users update it", perm)
		}
	case trustProject:
		if uid != euid {
			return fmt.Errorf("it is owned by user %d, not by the effective user", uid)
		}
		if perm&0o022 != 0 {
			return fmt.Errorf("its mode %04o lets other users replace its entries", perm)
		}
	case trustBoundary:
		if uid != euid {
			return fmt.Errorf("it is owned by user %d, not by the effective user", uid)
		}
		if perm&0o077 != 0 {
			return fmt.Errorf("its mode %04o lets other users access it", perm)
		}
	}
	return nil
}

func fileOwnerUID(info os.FileInfo) (int, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("its owner cannot be determined")
	}
	return int(st.Uid), nil
}

// verifyStateTrust verifies state.json through the handle it was read by:
// owned by the effective user, a regular file with a single hard link, not
// writable by other users, and without an ACL granting others write access.
func verifyStateTrust(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return untrustedState(fmt.Errorf("cannot inspect it: %w", err))
	}
	if !info.Mode().IsRegular() {
		return untrustedState(errors.New("it is not a regular file"))
	}
	uid, err := fileOwnerUID(info)
	if err != nil {
		return untrustedState(err)
	}
	if uid != os.Geteuid() {
		return untrustedState(fmt.Errorf("it is owned by user %d, not by the effective user", uid))
	}
	perm := info.Mode().Perm()
	if perm&0o022 != 0 {
		return untrustedState(fmt.Errorf("its mode %04o lets other users write it", perm))
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return untrustedState(errors.New("its link count cannot be determined"))
	}
	if st.Nlink != 1 {
		return untrustedState(fmt.Errorf("it has %d hard links", st.Nlink))
	}
	return verifyStateACL(f, info)
}
