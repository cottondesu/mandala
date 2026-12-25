//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// reproFilesystemReport replaces the platform file system report for the test
// and restores it afterwards.
func reproFilesystemReport(t *testing.T, report func(*os.File) (string, error)) {
	t.Helper()
	previous := outputParentFilesystem
	outputParentFilesystem = report
	t.Cleanup(func() { outputParentFilesystem = previous })
}

// TestOutputDirRefusesUnsupportedFilesystem checks that the file system rule
// is part of establishment: once the owner and mode rules accept the output
// parent, a report that refuses its file system stops the run with the
// diagnostic, exit status 1 upstream, and nothing created.
func TestOutputDirRefusesUnsupportedFilesystem(t *testing.T) {
	requireACLVerifier(t)
	base := reproResolvedTempDir(t)
	repo := reproDir(t, base, "source-root")
	parent := reproDir(t, base, "parent")
	before := reproSnapshot(t, base)
	cases := []struct {
		name   string
		report func(*os.File) (string, error)
		want   string
	}{
		{
			"a volume that projects ownership",
			func(*os.File) (string, error) { return "", errors.New(`exfat: file system type "exfat"`) },
			fmt.Sprintf(`-output parent %s is on an unsupported filesystem: exfat: file system type "exfat"; no evidence was written`, parent),
		},
		{
			"a report that fails",
			func(*os.File) (string, error) { return "", errors.New("fstatfs: input/output error") },
			fmt.Sprintf("-output parent %s is on an unsupported filesystem: fstatfs: input/output error; no evidence was written", parent),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			descriptors, countable := openDescriptorCount(t)
			reports := 0
			reproFilesystemReport(t, func(opened *os.File) (string, error) {
				reports++
				if opened == nil {
					t.Fatal("the report did not receive the opened output parent")
				}
				return c.report(opened)
			})
			out, err := establishOutputDir(filepath.Join(parent, "evidence"), repo, outputSetupHooks{})
			if err == nil || err.Error() != c.want {
				t.Fatalf("refusal = %v, want %s", err, c.want)
			}
			if out != nil {
				t.Fatal("a refused run returned an output directory")
			}
			if reports != 1 {
				t.Fatalf("the file system was reported %d times, want exactly once", reports)
			}
			reproAssertUntouched(t, base, before, "an output parent on an unsupported file system is refused before anything is created")
			assertNoDescriptorLeak(t, descriptors, countable)
		})
	}

	// Control: with the real report the same parent is accepted.
	out, err := establishOutputDir(filepath.Join(parent, "evidence"), repo, outputSetupHooks{})
	if err != nil {
		t.Fatalf("the real report refused the test parent: %v", err)
	}
	if !out.establishmentVerified {
		t.Error("the platform rule holds, so the directory must be recorded as verified")
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestOutputDirFilesystemSupportsTestDirectory runs the real platform report
// on the directory the suite itself uses: the allow-list has to admit the
// local file system development and CI run on (APFS on macOS; the ext family,
// tmpfs or overlayfs on Linux).
func TestOutputDirFilesystemSupportsTestDirectory(t *testing.T) {
	dir := reproResolvedTempDir(t)
	opened, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	name, err := outputParentFilesystem(opened)
	if err != nil {
		t.Fatalf("the test directory %s is on a file system the rule refuses: %v", dir, err)
	}
	if name == "" {
		t.Fatal("the report did not describe the file system")
	}
	t.Logf("output parent file system: %s", name)
}
