package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSecurityP11NoCgoBuildRefusesProjectOperations proves that a CLI built
// without cgo, which cannot verify macOS extended ACLs, refuses to touch a
// project rather than selecting it with an unverified protection, while its
// version output stays available.
func TestSecurityP11NoCgoBuildRefusesProjectOperations(t *testing.T) {
	binary := buildCLI(t)
	nocgo := buildCLIWithEnv(t, append(os.Environ(), "CGO_ENABLED=0"))
	base := t.TempDir()
	empty := filepath.Join(base, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	requireRefusal(t, "init by a build that cannot verify ACLs", run(t, nocgo, base, "--project", empty, "init", "Refused"), "mandala: E_STATE_INVALID: ", "this build cannot verify macOS extended ACLs; build with cgo enabled\n")
	entries, err := os.ReadDir(empty)
	if err != nil || len(entries) != 0 {
		t.Fatalf("a build that cannot verify ACLs wrote %d entries (%v), want none", len(entries), err)
	}

	// A project created by the verified build is refused as well, through the
	// explicit selection and through discovery from the working directory.
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Verified")
	before := snapshotTree(t, project)
	requireRefusal(t, "status by a build that cannot verify ACLs", run(t, nocgo, base, "--project", project, "status"), "mandala: E_STATE_INVALID: ", "this build cannot verify macOS extended ACLs; build with cgo enabled\n")
	requireRefusal(t, "clean by a build that cannot verify ACLs", run(t, nocgo, base, "--project", project, "clean"), "mandala: E_STATE_INVALID: ", "this build cannot verify macOS extended ACLs; build with cgo enabled\n")
	requireRefusal(t, "discovery by a build that cannot verify ACLs", run(t, nocgo, project, "show"), "mandala: E_STATE_INVALID: ", "this build cannot verify macOS extended ACLs; build with cgo enabled\n")
	requireUnchangedTree(t, "a build that cannot verify ACLs", project, before)
	if code, out, diagnostics := invokeCLI(t, nocgo, base, "--version"); code != 0 || !strings.HasPrefix(out, "mandala ") || diagnostics != "" {
		t.Fatalf("--version by a build that cannot verify ACLs: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
}

// buildCLIWithEnv builds the CLI with an environment of the test's choosing,
// so that a build variant such as one without cgo can be driven.
func buildCLIWithEnv(t *testing.T, env []string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "mandala-nocgo")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", binary, ".")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the CLI with a custom environment: %v\n%s", err, out)
	}
	return binary
}
