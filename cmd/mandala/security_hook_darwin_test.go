package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSecurityP13UnixBoundaryACL(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	boundary := boundaryPath(project)
	if err := os.Mkdir(boundary, 0o700); err != nil {
		t.Fatal(err)
	}
	runDarwinFixtureTool(t, "/bin/chmod", "+a", "everyone allow readsecurity", boundary)
	before := snapshotTree(t, project)
	r := runProject(t, binary, project, "init", "Refused")
	requireRefusal(t, "init with a macOS extended ACL", r, "mandala: E_STATE_INVALID: state directory ",
		"its macOS extended ACL names another principal\n")
	requireUnchangedTree(t, "extended ACL refusal", project, before)
	requireEmptyBoundary(t, project)
	runDarwinFixtureTool(t, "/bin/chmod", "-N", boundary)
	initProject(t, binary, project, "Verified without an extended ACL")
}

func TestSecurityI04UnsupportedFilesystem(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	image := filepath.Join(base, "fixture.dmg")
	mount := filepath.Join(base, "volume")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	runDarwinFixtureTool(t, "/usr/bin/hdiutil", "create", "-size", "40m", "-fs", "HFS+", "-volname", "MandalaFixture", image)
	runDarwinFixtureTool(t, "/usr/bin/hdiutil", "attach", "-nobrowse", "-mountpoint", mount, image)
	t.Cleanup(func() {
		if output, err := exec.Command("/usr/bin/hdiutil", "detach", mount).CombinedOutput(); err != nil {
			t.Errorf("detach temporary image: %v: %s", err, output)
		}
	})
	project := requireProjectDir(t, mount)
	before := snapshotTree(t, project)
	r := run(t, binary, base, "--project", project, "init", "Refused")
	requireRefusal(t, "init on HFS+", r, "mandala: E_STATE_INVALID: ancestor directory ",
		"filesystem \"hfs\" is outside the supported local filesystems; only APFS is supported\n")
	requireUnchangedTree(t, "HFS+ refusal", project, before)
}

func runDarwinFixtureTool(t *testing.T, tool string, args ...string) {
	t.Helper()
	if output, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v: %s", tool, args, err, output)
	}
}
