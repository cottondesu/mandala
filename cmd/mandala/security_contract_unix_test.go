//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// requireStatusRendered demands a successful status of the named goal.
func requireStatusRendered(t *testing.T, label string, r result, goal string) {
	t.Helper()
	// status exits 1 while required cells are open; either exit renders the goal.
	if (r.code != 0 && r.code != 1) || r.diagnostics != "" || !strings.HasPrefix(r.out, "goal: "+goal+"\n") {
		t.Fatalf("%s: exit=%d stdout=%q stderr=%q, want exit 0 or 1 rendering goal %q", label, r.code, r.out, r.diagnostics, goal)
	}
}

// TestSecurityP01ImplicitWorkingDirectoryControl keeps the Linux and macOS
// control for selecting the project from the working directory: a project
// held from the process working directory, selected again from a directory
// below it, and cleaned, all through the implicit selection.
func TestSecurityP01ImplicitWorkingDirectoryControl(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)

	requireSuccess(t, "init from the working directory", run(t, binary, project, "init", "Implicit control"))
	requireSuccess(t, "add from the working directory", run(t, binary, project, "add", "smoke"))
	requireStatusRendered(t, "status from the working directory", run(t, binary, project, "status"), "Implicit control")
	state := requireState(t, project)
	if !strings.Contains(string(state), "Implicit control") || !strings.Contains(string(state), "smoke") {
		t.Fatalf("state written through the implicit selection lacks the goal or the cell: %s", state)
	}

	deep := filepath.Join(project, "internal", "auth")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "done from a directory below the project", run(t, binary, deep, "done", "smoke"))
	requireStatusRendered(t, "status from a directory below the project", run(t, binary, deep, "status"), "Implicit control")
	// clean acts on the working directory or the explicit --project alone, so
	// it is run from the project root itself.
	requireSuccess(t, "clean from the working directory", run(t, binary, project, "clean"))
	requireNoState(t, project)
	requireEmptyBoundary(t, project)
}

// TestSecurityP02RelativeProjectControl keeps the Linux and macOS control for
// a relative --project: it is resolved from the working directory the process
// started in and acts on that project alone.
func TestSecurityP02RelativeProjectControl(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}

	requireSuccess(t, "init through a relative --project", run(t, binary, other, "--project", ".."+string(filepath.Separator)+"project", "init", "Relative control"))
	requireSuccess(t, "add through a relative --project", run(t, binary, other, "--project", "../project", "add", "smoke"))
	requireStatusRendered(t, "status through a relative --project", run(t, binary, other, "--project", "./../project", "status"), "Relative control")
	requireState(t, project)
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatalf("a relative --project left %d entries in the working directory (%v), want none", len(entries), err)
	}
}

// TestSecurityP09StickySharedAncestorRejected proves that a project below a
// world-writable sticky directory, the shape of a shared temporary directory,
// is refused for every operation even when the project and its boundary are
// themselves protected, and that nothing in it changes.
func TestSecurityP09StickySharedAncestorRejected(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	sticky := filepath.Join(base, "sticky")
	if err := os.Mkdir(sticky, 0o700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(sticky, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(sticky, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "init while the ancestor is protected", run(t, binary, base, "--project", project, "init", "Held"))
	requireSuccess(t, "add while the ancestor is protected", run(t, binary, base, "--project", project, "add", "kept"))
	if err := os.Chmod(sticky, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sticky, 0o700) })
	before := snapshotTree(t, base)
	if info, err := os.Stat(sticky); err != nil || info.Mode()&os.ModeSticky == 0 || info.Mode().Perm()&0o022 == 0 {
		t.Fatalf("the sticky ancestor is %v (%v), want a world-writable sticky directory", info, err)
	}

	r := run(t, binary, base, "--project", project, "add", "refused")
	requireTrustRefusal(t, "add below a sticky shared ancestor", r, "ancestor directory")
	if !strings.Contains(r.diagnostics, "lets other users update it") {
		t.Fatalf("add below a sticky shared ancestor: refusal %q does not name the updatable ancestor", r.diagnostics)
	}
	requireTrustRefusal(t, "status below a sticky shared ancestor", run(t, binary, base, "--project", project, "status"), "ancestor directory")
	requireTrustRefusal(t, "init below a sticky shared ancestor", run(t, binary, base, "--project", other, "init", "Refused"), "ancestor directory")
	requireTrustRefusal(t, "discovery from below a sticky shared ancestor", run(t, binary, project, "status"), "ancestor directory")
	requireUnchangedTree(t, "operations below a sticky shared ancestor", base, before)

	if err := os.Chmod(sticky, 0o700); err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "add once the ancestor is protected", run(t, binary, base, "--project", project, "add", "resumed"))
}

// TestSecurityP10UnverifiableSearchLevelRejected proves that a directory on
// the selected path that cannot be opened, and so cannot be verified, is
// refused instead of being searched past or through.
func TestSecurityP10UnverifiableSearchLevelRejected(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	project := filepath.Join(locked, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "init before the ancestor becomes unverifiable", run(t, binary, base, "--project", project, "init", "Held"))
	before := snapshotTree(t, base)
	if err := os.Chmod(locked, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })

	refused := func(label string, r result) {
		t.Helper()
		requireRefusal(t, label, r, "mandala: E_STATE_INVALID: ", " permission denied\n")
		if !strings.Contains(r.diagnostics, " cannot be held for verification: ") {
			t.Fatalf("%s: refusal %q does not report the open failure", label, r.diagnostics)
		}
	}
	refused("an explicit project below an unverifiable ancestor", run(t, binary, base, "--project", project, "add", "smoke"))
	refused("an explicit unverifiable ancestor", run(t, binary, base, "--project", locked, "status"))
	refused("discovery from below an unverifiable ancestor", run(t, binary, project, "status"))

	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	requireUnchangedTree(t, "operations below an unverifiable ancestor", base, before)
	requireSuccess(t, "add once the ancestor can be held", run(t, binary, base, "--project", project, "add", "smoke"))
}
