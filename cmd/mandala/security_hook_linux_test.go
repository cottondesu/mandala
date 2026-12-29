package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// outOfScopeFilesystemRefusal proves on Linux that a project on a memory-backed
// filesystem that the design does not admit is refused before anything is
// written, even though the directory is owned by the effective user and
// protected like a legitimate project.
func outOfScopeFilesystemRefusal(t *testing.T, binary string) {
	t.Helper()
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
