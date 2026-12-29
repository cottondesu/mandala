//go:build windows

package mandala

import (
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

// Project paths crossing any reparse point lack a protected namespace proof.
func TestWindowsRejectsAReparsePointInTheProjectPath(t *testing.T) {
	for _, kind := range []struct {
		name   string
		create func(t *testing.T, link, target string)
	}{
		{"junction", createDirectoryJunction},
		{"symlink", createDirectorySymlink},
	} {
		t.Run(kind.name, func(t *testing.T) {
			base := t.TempDir()
			project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
			if err := os.Mkdir(filepath.Join(project, "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, "link")
			kind.create(t, link, project)
			state := snapshotStateFile(t, batchStatePath(project))

			for _, path := range []string{link, filepath.Join(link, "nested")} {
				code, out, diagnostic := runTestCommand(base, "--project", path, "add", "beta")
				if code != 2 || out != "" || !strings.Contains(diagnostic, "links and reparse points are unsupported") ||
					!strings.HasPrefix(diagnostic, "mandala: E_STATE_INVALID: ") {
					t.Fatalf("project path %q: exit=%d stdout=%q stderr=%q, want refusal at the reparse point", path, code, out, diagnostic)
				}
			}
			state.requireUnchanged(t, "the refused project paths changed state")
		})
	}
}

// The .mandala entry itself is the project boundary and must be a plain
// directory: a junction or symbolic link in that position is refused instead
// of being followed to another directory, for every way of selecting the
// project.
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
			state, err := os.ReadFile(batchStatePath(project))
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
			if err := os.Mkdir(filepath.Join(project, "nested"), 0700); err != nil {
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
