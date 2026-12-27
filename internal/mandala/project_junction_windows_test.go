//go:build windows

package mandala

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// createDirectoryJunction makes link a directory junction to target and skips
// the test when the platform cannot create one. The junction is removed like
// an entry, without touching the target.
func createDirectoryJunction(t *testing.T, link, target string) {
	t.Helper()
	output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Skipf("directory junction unavailable: %v: %s", err, output)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Logf("remove junction %s: %v", link, err)
		}
	})
}

// createDirectorySymlink makes link a directory symbolic link to target and
// skips the test when the platform cannot create one.
func createDirectorySymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("directory symbolic link unavailable: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Logf("remove symbolic link %s: %v", link, err)
		}
	})
}

// A junction in the --project path is a path component, not a project
// boundary: the project is selected through it and its state is updated where
// the project lives.
func TestWindowsProjectOverrideThroughAJunctionSelectsTheTarget(t *testing.T) {
	const contract = "--project through a directory junction selects the project it leads to"
	base := t.TempDir()
	project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
	link := filepath.Join(base, "link")
	createDirectoryJunction(t, link, project)
	code, out, diagnostics := runTestCommand(base, "--project", "link", "add", "beta")
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("%s: add through the junction returned %d, stdout %q, stderr %q", contract, code, out, diagnostics)
	}
	state, err := os.ReadFile(filepath.Join(project, ".mandala", "state.json"))
	if err != nil {
		t.Fatalf("%s: read the state of %s: %v", contract, project, err)
	}
	if !bytes.Contains(state, []byte(`"beta"`)) {
		t.Errorf("%s: the state of the project behind the junction was not updated: %s", contract, state)
	}
	requireOnlyStateFile(t, link)
	code, out, diagnostics = runTestCommand(link, "status", "--json")
	if code > 1 || diagnostics != "" || !bytes.Contains([]byte(out), []byte(`"beta"`)) {
		t.Errorf("%s: status through the junction returned %d, stdout %q, stderr %q",
			contract, code, out, diagnostics)
	}
}

// Discovery from a directory reached through a junction finds the nearest
// project boundary, whether the junction is the project itself or leads to
// the directory holding the project.
func TestWindowsDiscoveryCrossesAJunction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target func(project string) string
		start  func(project, link string) string
	}{
		{"the junction is the project",
			func(project string) string { return project },
			func(_, link string) string { return filepath.Join(link, "nested", "deep") }},
		{"the junction holds the project",
			func(project string) string { return filepath.Dir(project) },
			func(_, link string) string { return filepath.Join(link, "project", "nested", "deep") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const contract = "discovery from below a directory junction finds the project"
			base := t.TempDir()
			project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
			link := filepath.Join(base, "link")
			createDirectoryJunction(t, link, tc.target(project))
			start := tc.start(project, link)
			if err := os.MkdirAll(start, 0700); err != nil {
				t.Fatalf("create %s: %v", start, err)
			}
			code, out, diagnostics := runTestCommand(start, "add", "beta")
			if code != 0 || out != "" || diagnostics != "" {
				t.Fatalf("%s: add from %s returned %d, stdout %q, stderr %q",
					contract, start, code, out, diagnostics)
			}
			state, err := os.ReadFile(filepath.Join(project, ".mandala", "state.json"))
			if err != nil {
				t.Fatalf("%s: read the state of %s: %v", contract, project, err)
			}
			if !bytes.Contains(state, []byte(`"beta"`)) {
				t.Errorf("%s: the state of the project behind the junction was not updated: %s", contract, state)
			}
			requireOnlyStateFile(t, project)
		})
	}
}

// The .mandala entry itself is the project boundary and must be a plain
// directory: a junction or symbolic link in that position is refused instead
// of being followed to another directory.
func TestWindowsRejectsAReparsePointAsTheProjectBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		place func(t *testing.T, link, target string)
	}{
		{"junction", createDirectoryJunction},
		{"symbolic link", createDirectorySymlink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const contract = "a .mandala entry that is a reparse point is not a project boundary"
			base := t.TempDir()
			project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
			other := filepath.Join(base, "other")
			if err := os.MkdirAll(other, 0700); err != nil {
				t.Fatalf("create %s: %v", other, err)
			}
			state, err := os.ReadFile(filepath.Join(project, ".mandala", "state.json"))
			if err != nil {
				t.Fatalf("read the state of %s: %v", project, err)
			}
			// The boundary would be complete if the entry were followed.
			if err := os.WriteFile(filepath.Join(other, "state.json"), state, 0600); err != nil {
				t.Fatalf("copy the state to %s: %v", other, err)
			}
			original := filepath.Join(project, ".mandala.real")
			if err := os.Rename(filepath.Join(project, ".mandala"), original); err != nil {
				t.Fatalf("move the project boundary away: %v", err)
			}
			tc.place(t, filepath.Join(project, ".mandala"), other)
			message := fmt.Sprintf("%q is not a regular directory",
				filepath.Join(canonicalPath(t, project), ".mandala"))
			if err := os.MkdirAll(filepath.Join(project, "nested"), 0700); err != nil {
				t.Fatalf("create a directory below the project: %v", err)
			}
			for _, start := range []string{project, filepath.Join(project, "nested")} {
				code, out, diagnostics := runTestCommand(start, "status", "--json")
				requireStateRefusal(t, contract+" (status from "+start+")", code, out, diagnostics,
					"mandala: E_STATE_INVALID: "+message+"\n")
			}
			for _, args := range [][]string{
				{"--project", project, "show", "--json"},
				{"--project", project, "add", "beta"},
				{"--project", project, "clean"},
			} {
				code, out, diagnostics := runTestCommand(base, args...)
				requireStateRefusal(t, contract+" ("+strings.Join(args, " ")+")", code, out, diagnostics,
					"mandala: E_STATE_INVALID: "+message+"\n")
			}
			if _, err := Load(project); err == nil {
				t.Errorf("%s: Load followed the %s at the project boundary", contract, tc.name)
			} else {
				requireProblem(t, contract+" (Load)", err, "E_STATE_INVALID", message)
			}
			// The state the entry leads to, and the moved boundary, are untouched.
			requireStateFileBytes(t, contract, filepath.Join(other, "state.json"), state)
			requireStateFileBytes(t, contract, filepath.Join(original, "state.json"), state)
		})
	}
}
