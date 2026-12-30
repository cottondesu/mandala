//go:build darwin && cgo

package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func addDarwinACL(t *testing.T, path, entry string) {
	t.Helper()
	if result, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
		t.Fatalf("set ACL on %s: %v (%s)", path, err, result)
	}
}

func TestDarwinOutputACL(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entry    string
		refusal  string
		ancestor bool
	}{
		{name: "no ACL"},
		{name: "deny only", entry: "everyone deny delete"},
		{name: "read only", entry: "everyone allow list,search,readattr"},
		{name: "write allow", entry: "everyone allow writeattr", refusal: "grants write or change permissions"},
		{name: "ancestor write allow", entry: "everyone allow delete_child", refusal: "grants write or change permissions", ancestor: true},
		{name: "inherit only", entry: "everyone allow list,file_inherit,directory_inherit,only_inherit", refusal: "inheritable or inherited allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := reproResolvedTempDir(t)
			parent := reproDir(t, base, "parent")
			source := reproDir(t, base, "source")
			reproSentinelFile(t, base)
			target := parent
			if tc.ancestor {
				target = base
			}
			if tc.entry != "" {
				addDarwinACL(t, target, tc.entry)
				t.Cleanup(func() {
					if view, err := exec.Command("/bin/chmod", "-N", target).CombinedOutput(); err != nil {
						t.Errorf("remove fixture ACL: %v (%s)", err, view)
					}
				})
			}
			before := reproSnapshot(t, base)
			// Taken before the call whether or not macOS reports
			// descriptors: the ACL assertions run either way, and the
			// leak check after them does not pass on a reading that
			// could not be taken.
			descriptors := readOpenDescriptors(t)
			out, err := createOutputDir(filepath.Join(parent, "evidence"), source)
			if tc.refusal != "" {
				if out != nil || err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("setup = %v, %v; want %q", out, err, tc.refusal)
				}
				reproAssertUntouched(t, base, before, "ACL refusal occurs before any output is created")
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if !out.establishmentVerified {
					t.Error("output was not verified")
				}
				if err := out.Close(); err != nil {
					t.Fatal(err)
				}
			}
			requireNoDescriptorLeak(t, descriptors)
		})
	}
}

func TestDarwinOutputACLInheritedAllow(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	ancestor := reproDir(t, base, "ancestor")
	addDarwinACL(t, ancestor, "everyone allow list,directory_inherit,only_inherit")
	parent := reproDir(t, ancestor, "parent")
	reproSentinelFile(t, base)
	view, err := exec.Command("/bin/ls", "-lde", parent).CombinedOutput()
	if err != nil || !strings.Contains(string(view), "inherited") {
		t.Fatalf("fixture did not inherit the allow ACE: %v (%s)", err, view)
	}
	if view, err := exec.Command("/bin/chmod", "-N", ancestor).CombinedOutput(); err != nil {
		t.Fatalf("remove original ACE: %v (%s)", err, view)
	}
	before := reproSnapshot(t, base)
	if _, err := createOutputDir(filepath.Join(parent, "evidence"), source); err == nil || !strings.Contains(err.Error(), "inheritable or inherited allow") {
		t.Fatalf("inherited allow refusal = %v", err)
	}
	reproAssertUntouched(t, base, before, "the inherited allow on the pinned parent is refused")
}

func TestDarwinOutputACLReadFailure(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	parent := reproDir(t, base, "parent")
	reproSentinelFile(t, base)
	before := reproSnapshot(t, base)
	descriptors := readOpenDescriptors(t)

	var checked *os.File
	t.Cleanup(func() { inspectDarwinACL = readDarwinACL })
	inspectDarwinACL = func(f *os.File, expected os.FileInfo) error {
		if filepath.Clean(f.Name()) != parent {
			return readDarwinACL(f, expected)
		}
		checked = f
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		err := readDarwinACL(f, expected)
		if !errors.Is(err, syscall.EBADF) {
			t.Fatalf("ACL retrieval with closed descriptor = %v, want EBADF", err)
		}
		return err
	}
	out, err := createOutputDir(filepath.Join(parent, "evidence"), source)
	if checked == nil || out != nil || err == nil || !strings.Contains(err.Error(), "cannot read macOS extended ACL") {
		t.Fatalf("setup did not refuse the native ACL read error: %v, %v", out, err)
	}
	reproAssertUntouched(t, base, before, "an ACL read error prevents creation")
	requireNoDescriptorLeak(t, descriptors)
}

func TestDarwinOutputACLParentSwap(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	parent := reproDir(t, base, "parent")
	existing := reproDir(t, base, "other")
	addDarwinACL(t, existing, "everyone allow delete_child")
	reproSentinelFile(t, existing)
	before := reproSnapshot(t, existing)
	moved := filepath.Join(base, "parent-moved")

	out, err := establishOutputDir(filepath.Join(parent, "evidence"), source, outputSetupHooks{
		beforeParentWalk: func(string) error {
			if err := os.Rename(parent, moved); err != nil {
				return err
			}
			return os.Rename(existing, parent)
		},
	})
	if out != nil || err == nil || !strings.Contains(err.Error(), "grants write or change permissions") {
		t.Fatalf("setup did not refuse the replacement parent's ACL: %v, %v", out, err)
	}
	reproAssertUntouched(t, parent, before, "the replacement parent's ACL is checked before mkdir")
	if _, err := os.Lstat(filepath.Join(moved, "evidence")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the original parent was written to: %v", err)
	}
}
