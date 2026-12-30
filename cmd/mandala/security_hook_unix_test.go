//go:build linux || darwin

package main

import (
	"os"
	"strconv"
	"syscall"
	"testing"
)

// The Unix hooks change the protection of a held directory with chmod alone,
// so every refusal below is traced to a permission the operating system
// reports for the directory itself.

func makeDirectoryProtected(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatalf("chmod %s to %o: %v", dir, mode, err)
	}
}

func makeProjectRootUntrusted(t *testing.T, root string) {
	t.Helper()
	makeDirectoryProtected(t, root, 0o777)
}

func makeProjectRootTrusted(t *testing.T, root string) {
	t.Helper()
	makeDirectoryProtected(t, root, 0o700)
}

func makeAncestorUntrusted(t *testing.T, base string) {
	t.Helper()
	makeDirectoryProtected(t, base, 0o777)
}

func makeAncestorTrusted(t *testing.T, base string) {
	t.Helper()
	makeDirectoryProtected(t, base, 0o700)
}

func makeBoundaryReadableByOthers(t *testing.T, dir string) {
	t.Helper()
	makeDirectoryProtected(t, dir, 0o755)
}

func makeBoundaryPrivate(t *testing.T, dir string) {
	t.Helper()
	makeDirectoryProtected(t, dir, 0o700)
}

func makeBoundaryUnwritable(t *testing.T, dir string) {
	t.Helper()
	makeDirectoryProtected(t, dir, 0o500)
}

func makeBoundaryWritable(t *testing.T, dir string) {
	t.Helper()
	makeDirectoryProtected(t, dir, 0o700)
}

// protectionSnapshot records the mode and owner of a directory, so a test can
// prove that a refusal changed no protection.
func protectionSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	return map[string]string{"mode": info.Mode().String(), "owner": ownerDescription(info)}
}

func requireSameProtection(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after := protectionSnapshot(t, dir)
	if len(after) != len(before) {
		t.Fatalf("protection of %s changed from %v to %v", dir, before, after)
	}
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("protection of %s changed %s from %q to %q", dir, name, want, after[name])
		}
	}
}

// ownerUID reports the user that owns a directory on a Unix system.
func ownerUID(info os.FileInfo) int {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return -1
}

// ownerDescription names the owner for a protection snapshot.
func ownerDescription(info os.FileInfo) string {
	return "uid " + strconv.Itoa(ownerUID(info))
}

// verifyNewBoundaryProtection checks that a boundary this build created is
// owned by the effective user and denies every other user access.
func verifyNewBoundaryProtection(t *testing.T, root string) {
	t.Helper()
	info, err := os.Stat(boundaryPath(root))
	if err != nil {
		t.Fatalf("stat new boundary: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("new boundary mode is %o, want 700 so that only the owner can enter it", info.Mode().Perm())
	}
	if ownerUID(info) != os.Getuid() {
		t.Fatalf("new boundary owner is %d, want the effective user %d", ownerUID(info), os.Getuid())
	}
}
