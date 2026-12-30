package main

// Security contract cases P04, P05 and P12 of
// acceptance-and-compatibility.md (security P5) for Windows, exercised
// through the real binary. Windows selects a project only by an explicit,
// fully qualified local drive path on a fixed NTFS volume, and refuses every
// other form before it resolves anything.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const windowsWorkingDirectoryRefusal = "mandala: E_STATE_INVALID: selecting a project from the working directory is not supported on Windows; pass --project C:\\path\\to\\project\n"

func windowsRelativeRefusal(path string) string {
	// The diagnostic quotes the path the way Go's %q does, so a backslash in a
	// relative path is doubled.
	return "mandala: E_STATE_INVALID: --project " + strconv.Quote(path) + " must be a fully qualified local drive path such as C:\\path\\to\\project on Windows\n"
}

// requireNothingCreated proves that a refusal left the directory as it was
// and created no boundary in it.
func requireNothingCreated(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(boundaryPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("%s holds a boundary or cannot be inspected: %v", dir, err)
	}
}

func TestSecurityP04ImplicitWorkingDirectoryRefusedOnWindows(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	alongside := filepath.Join(base, "alongside")
	if err := os.Mkdir(alongside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alongside, "ops.json"), []byte(integrationBatchInput), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, base)

	for _, args := range [][]string{
		{"init", "Goal"},
		{"status"},
		{"clean"},
		{"batch", "--file", "ops.json"},
	} {
		dir := project
		if args[0] == "batch" {
			dir = alongside
		}
		requireRefusal(t, commandLabel(args), run(t, binary, dir, args...), windowsWorkingDirectoryRefusal, "")
	}

	// Help and version need no project and stay unchanged.
	help := run(t, binary, project, "--help")
	if help.code != 0 || !strings.HasPrefix(help.out, "Usage: mandala [--project DIR] <command> [flags] [arguments]\n") || help.diagnostics != "" {
		t.Fatalf("--help: exit=%d stdout=%q stderr=%q, want exit 0 and the usage", help.code, help.out, help.diagnostics)
	}
	version := run(t, binary, project, "--version")
	if version.code != 0 || !strings.HasPrefix(version.out, "mandala ") || version.diagnostics != "" {
		t.Fatalf("--version: exit=%d stdout=%q stderr=%q, want exit 0 and the version", version.code, version.out, version.diagnostics)
	}

	// Syntax stays E_USAGE, judged before the selection.
	requireRefusal(t, "mandala unknown", run(t, binary, project, "unknown"), "mandala: E_USAGE: unknown command \"unknown\"\n", "")
	requireRefusal(t, "mandala batch", run(t, binary, alongside, "batch"), "mandala: E_USAGE: batch requires --file\n", "")

	requireUnchangedTree(t, "implicit selection refusals", base, before)
	requireNothingCreated(t, project)

	// The same directory is a project when it is named by its drive path.
	requireSuccess(t, commandLabel([]string{"--project", project, "init", "Goal"}), run(t, binary, alongside, "--project", project, "init", "Goal"))
	requireState(t, project)
}

func TestSecurityP05RelativeProjectRefusedOnWindows(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "ops.json"), []byte(integrationBatchInput), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, base)

	for _, path := range []string{".", "project", `..\project`, `sub\..\project`} {
		args := []string{"--project", path, "init", "Goal"}
		requireRefusal(t, commandLabel(args), run(t, binary, other, args...), windowsRelativeRefusal(path), "")
		args = []string{"--project", path, "status"}
		requireRefusal(t, commandLabel(args), run(t, binary, project, args...), windowsRelativeRefusal(path), "")
	}

	// A batch input is judged before the selection, and the relative
	// selection is then refused after the input was accepted.
	args := []string{"--project", "project", "batch", "--file", "ops.json"}
	requireRefusal(t, commandLabel(args), run(t, binary, other, args...), windowsRelativeRefusal("project"), "")
	args = []string{"--project", "project", "batch", "--file", "absent.json"}
	requireRefusal(t, commandLabel(args), run(t, binary, other, args...), "mandala: E_IO: inspect batch input: ", "\n")

	requireUnchangedTree(t, "relative selection refusals", base, before)
	requireNothingCreated(t, project)
}

func TestSecurityP12UntrustedWindowsBoundaryRejected(t *testing.T) {
	binary := buildCLI(t)

	t.Run("inherited_other_readable_boundary", func(t *testing.T) {
		base := t.TempDir()
		project := requireProjectDir(t, base)
		// The project grants Everyone read access and the boundary, created
		// by a plain mkdir, inherits it.
		icacls(t, project, "/grant", "*S-1-1-0:(OI)(CI)RX")
		if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
			t.Fatal(err)
		}
		acl := protectionSnapshot(t, boundaryPath(project))
		before := snapshotTree(t, base)

		args := []string{"--project", project, "init", "Goal"}
		requireTrustRefusal(t, commandLabel(args), run(t, binary, base, args...), "state directory")
		requireTrustRefusal(t, commandLabel([]string{"--project", project, "add", "x"}), run(t, binary, base, "--project", project, "add", "x"), "state directory")
		requireTrustRefusal(t, commandLabel([]string{"--project", project, "status"}), run(t, binary, base, "--project", project, "status"), "state directory")
		requireTrustRefusal(t, commandLabel([]string{"--project", project, "clean"}), run(t, binary, base, "--project", project, "clean"), "state directory")

		// The refusal rewrites nothing.
		requireSameProtection(t, boundaryPath(project), acl)
		requireUnchangedTree(t, "inherited boundary refusals", base, before)
	})

	t.Run("unresolvable_principal_boundary", func(t *testing.T) {
		base := t.TempDir()
		project := requireProjectDir(t, base)
		if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
			t.Fatal(err)
		}
		// A principal no authority can resolve: a rule mandala cannot judge
		// is refused rather than assumed harmless.
		const unresolvedSID = "S-1-5-21-999-888-777-1001"
		acl := grantUnresolvedSID(t, boundaryPath(project), unresolvedSID)
		before := snapshotTree(t, base)

		args := []string{"--project", project, "init", "Goal"}
		requireTrustRefusal(t, commandLabel(args), run(t, binary, base, args...), "state directory")
		requireTrustRefusal(t, commandLabel([]string{"--project", project, "clean"}), run(t, binary, base, "--project", project, "clean"), "state directory")

		if after := readFixtureSDDL(t, boundaryPath(project)); after != acl {
			t.Fatal("the refusal changed the boundary security descriptor")
		}
		requireUnchangedTree(t, "unresolvable principal refusals", base, before)
	})

	t.Run("temporary_drive_mapping", func(t *testing.T) {
		base := t.TempDir()
		mapping := filepath.Join(base, "mapping")
		if err := os.Mkdir(mapping, 0o700); err != nil {
			t.Fatal(err)
		}
		drive := freeDriveLetter(t)
		if out, err := exec.Command("subst", drive+":", mapping).CombinedOutput(); err != nil {
			t.Fatalf("subst %s: %v\n%s", drive, err, out)
		}
		t.Cleanup(func() {
			if out, err := exec.Command("subst", drive+":", "/D").CombinedOutput(); err != nil {
				t.Logf("subst %s /D: %v\n%s", drive, err, out)
			}
		})
		project := drive + `:\project`
		if err := os.Mkdir(filepath.Join(mapping, "project"), 0o700); err != nil {
			t.Fatal(err)
		}

		// A substituted letter names the same directory through a mapping
		// this user controls; the path is not a local volume.
		for _, args := range [][]string{
			{"--project", project, "init", "Goal"},
			{"--project", project, "status"},
			{"--project", project, "clean"},
		} {
			r := run(t, binary, base, args...)
			requireTrustRefusal(t, commandLabel(args), r, "ancestor directory")
			if !strings.Contains(r.diagnostics, "substituted, network or virtual mapping") {
				t.Fatalf("%s: stderr %q, want the mapping refusal", commandLabel(args), r.diagnostics)
			}
		}
		requireNothingCreated(t, filepath.Join(mapping, "project"))
	})

	t.Run("device_or_unc_path", func(t *testing.T) {
		base := t.TempDir()
		before := snapshotTree(t, base)
		for _, path := range []string{
			`\\localhost\c$\Windows`,
			`\\?\C:\Windows`,
			`\\.\C:\Windows`,
			`C:Windows`,
			`\Windows`,
		} {
			args := []string{"--project", path, "add", "x"}
			requireRefusal(t, commandLabel(args), run(t, binary, base, args...), windowsRelativeRefusal(path), "")
		}
		requireUnchangedTree(t, "path form refusals", base, before)
	})
	t.Run("reparse_points", func(t *testing.T) {
		base := t.TempDir()
		project := requireProjectDir(t, base)
		initProject(t, binary, project, "Kept")
		state := snapshotTree(t, project)

		junction := filepath.Join(base, "junction")
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, project).CombinedOutput(); err != nil {
			t.Fatalf("create fixture junction: %v: %s", err, output)
		}
		t.Cleanup(func() {
			if err := os.Remove(junction); err != nil {
				t.Error(err)
			}
		})
		link := filepath.Join(base, "symlink")
		if err := os.Symlink(project, link); err != nil {
			t.Fatalf("create fixture symlink: %v", err)
		}
		for _, path := range []string{junction, link} {
			args := []string{"--project", path, "add", "Refused"}
			requireRefusal(t, commandLabel(args), run(t, binary, base, args...),
				"mandala: E_STATE_INVALID: ", "links and reparse points are unsupported on this path\n")
		}
		requireUnchangedTree(t, "invalid reparse paths", project, state)
	})

}

// freeDriveLetter returns a drive letter that subst can map now.
func freeDriveLetter(t *testing.T) string {
	t.Helper()
	target := t.TempDir()
	for _, letter := range []string{"Z", "Y", "X", "W", "V", "U", "T", "S", "R", "Q", "P", "O", "N", "M"} {
		cmd := exec.Command("subst", letter+":", target)
		if err := cmd.Run(); err == nil {
			if out, err := exec.Command("subst", letter+":", "/D").CombinedOutput(); err != nil {
				t.Fatalf("subst %s /D: %v\n%s", letter, err, out)
			}
			return letter
		}
	}
	t.Fatal("no free drive letter for a substitute mapping")
	return ""
}

// TestSecurityWindowsAdministratorsOwnedProjectRefused shows that a project
// directory owned by BUILTIN\Administrators is refused for the effective
// user, although that group is trusted for ancestors: the design requires
// the selected project, its boundary and its state to be owned by the user
// themselves. Changing an owner needs the elevation hosted runners have; a
// process without it cannot build the fixture and skips.
func TestSecurityWindowsAdministratorsOwnedProjectRefused(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	requireProjectDir(t, base)
	project := filepath.Join(base, "project")
	out, err := exec.Command("icacls", project, "/setowner", "*S-1-5-32-544").CombinedOutput()
	if err != nil {
		t.Skipf("this process cannot change a directory owner: %v\n%s", err, out)
	}
	args := []string{"--project", project, "init", "Goal"}
	r := run(t, binary, base, args...)
	requireTrustRefusal(t, commandLabel(args), r, "project directory")
	if !strings.Contains(r.diagnostics, "it is owned by S-1-5-32-544, not by this user or a trusted administrator") {
		t.Fatalf("%s: stderr %q does not name the owning group", commandLabel(args), r.diagnostics)
	}
	requireNothingCreated(t, project)
}
