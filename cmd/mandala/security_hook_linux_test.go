package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestSecurityI04UnsupportedFilesystem proves on Linux that a project on a memory-backed
// filesystem that the design does not admit is refused before anything is
// written, even though the directory is owned by the effective user and
// protected like a legitimate project.
func TestSecurityI04UnsupportedFilesystem(t *testing.T) {
	binary := buildCLI(t)
	const shared = "/dev/shm"
	info, err := os.Stat(shared)
	if err != nil || !info.IsDir() {
		t.Fatalf("%s is not available for the out-of-scope filesystem case: %v", shared, err)
	}
	base, err := os.MkdirTemp(shared, "mandala-security-")
	if err != nil {
		t.Fatalf("create a directory on the memory filesystem: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	project := filepath.Join(base, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatalf("create project directory: %v", err)
	}
	r := run(t, binary, base, "--project", project, "init", "Refused")
	requireTrustRefusal(t, "init on the memory filesystem", r, "ancestor directory")
	if !strings.Contains(r.diagnostics, "outside the supported local filesystems") {
		t.Fatalf("init on the memory filesystem: refusal %q does not name the unsupported filesystem", r.diagnostics)
	}
	entries, err := os.ReadDir(project)
	if err != nil || len(entries) != 0 {
		t.Fatalf("init on the memory filesystem wrote %d entries (%v), want none", len(entries), err)
	}
}

// Install an actual named-user ACL with a zero effective mask. The mode
// remains 0700, so the project can refuse the named ACL specifically.
func TestSecurityP13UnixBoundaryACL(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	boundary := boundaryPath(project)
	if err := os.Mkdir(boundary, 0o700); err != nil {
		t.Fatal(err)
	}
	access := namedPOSIXACL()
	if err := syscall.Setxattr(boundary, "system.posix_acl_access", access, 0); err != nil {
		t.Fatalf("set POSIX ACL: %v", err)
	}
	before := snapshotTree(t, project)
	r := runProject(t, binary, project, "init", "Refused")
	requireRefusal(t, "init with a named POSIX ACL", r, "mandala: E_STATE_INVALID: state directory ",
		"its POSIX ACL names another principal\n")
	requireUnchangedTree(t, "POSIX ACL refusal", project, before)
	requireEmptyBoundary(t, project)
	if err := syscall.Removexattr(boundary, "system.posix_acl_access"); err != nil {
		t.Fatal(err)
	}
	initProject(t, binary, project, "Verified without a named ACL")
}

func namedPOSIXACL() []byte {
	// Linux POSIX ACL xattrs use little-endian version, tag, permission and ID.
	const owner, user, group, mask, other = 1, 2, 4, 16, 32
	const unused = ^uint32(0)
	id := uint32(65534)
	if id == uint32(os.Geteuid()) {
		id = 65533
	}
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, permissions uint16
		id               uint32
	}{{owner, 7, unused}, {user, 4, id}, {group, 0, unused}, {mask, 0, unused}, {other, 0, unused}} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.permissions)
		acl = binary.LittleEndian.AppendUint32(acl, entry.id)
	}
	return acl
}

func TestSecurityI04LinuxDefaultACL(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	if err := syscall.Setxattr(project, "system.posix_acl_default", namedPOSIXACL(), 0); err != nil {
		t.Fatalf("set default POSIX ACL: %v", err)
	}
	before := snapshotTree(t, project)
	r := runProject(t, binary, project, "init", "Refused")
	requireRefusal(t, "init with an incompatible default ACL", r,
		"mandala: E_STATE_INVALID: project directory ", "its POSIX ACL names another principal\n")
	requireUnchangedTree(t, "default POSIX ACL refusal", project, before)
	if err := syscall.Removexattr(project, "system.posix_acl_default"); err != nil {
		t.Fatal(err)
	}
	initProject(t, binary, project, "Verified without a named default ACL")
}
