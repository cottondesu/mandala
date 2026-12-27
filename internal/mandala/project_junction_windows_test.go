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

// Windows follows a directory junction (a mount point reparse point) in the
// components of a path as it follows a symbolic link. The project directory,
// a --project override and the ancestors of a start directory are components
// of the path to the project, not its boundary: they are followed to the
// directory they lead to, and a junction there is no reason to refuse. Only
// the .mandala entry is a project boundary and must be a plain directory.
//
// These tests need native Windows. Their expectations follow the Go 1.26
// standard library and the baseline command: filepath.EvalSymlinks leaves a
// junction in the final position of a path in place (the directory it leads
// to is opened), and fails with ENOTDIR for a junction in the middle of a
// path, which the baseline already reported as an ordinary path failure.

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

// requireSelectedStateDirectory selects the project from start and fails the
// test unless its state directory is the one at want.
func requireSelectedStateDirectory(t *testing.T, contract, start, want string) {
	t.Helper()
	selected, err := selectProject(start, "")
	if err != nil {
		t.Fatalf("%s: select the project from %s: %v", contract, start, err)
	}
	defer selected.Close()
	opened, err := selected.dir.Stat(".")
	if err != nil {
		t.Fatalf("%s: read the identity of the selected state directory: %v", contract, err)
	}
	if !os.SameFile(opened, directoryIdentity(t, want)) {
		t.Errorf("%s: the project selected from %s holds a state directory other than %s", contract, start, want)
	}
}

// A project directory that is a junction is selected through the junction:
// as the working directory, as a relative or absolute --project override, and
// the state is updated where the project lives.
func TestWindowsProjectDirectoryIsFollowedWhenItIsAJunction(t *testing.T) {
	const contract = "a project directory that is a junction is selected through the junction"
	base := t.TempDir()
	project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
	link := filepath.Join(base, "link")
	createDirectoryJunction(t, link, project)
	requireSelectedStateDirectory(t, contract, link, filepath.Join(project, ".mandala"))
	for _, tc := range []struct {
		name  string
		start string
		args  []string
		shows string // output the command must print, if any
	}{
		{"working directory is the junction", link, []string{"add", "beta"}, ""},
		{"relative --project through the junction", base, []string{"--project", "link", "mark", "beta", "done"}, ""},
		{"absolute --project through the junction", base, []string{"--project", link, "show", "--json"}, `"beta"`},
	} {
		code, out, diagnostics := runTestCommand(tc.start, tc.args...)
		if code != 0 || diagnostics != "" {
			t.Errorf("%s: %s returned %d, stdout %q, stderr %q", contract, tc.name, code, out, diagnostics)
		}
		if tc.shows != "" && !bytes.Contains([]byte(out), []byte(tc.shows)) {
			t.Errorf("%s: %s did not show the state of the project behind the junction: %q", contract, tc.name, out)
		}
	}
	state, err := os.ReadFile(batchStatePath(project))
	if err != nil {
		t.Fatalf("%s: read the state of the project: %v", contract, err)
	}
	if !bytes.Contains(state, []byte(`"beta"`)) || !bytes.Contains(state, []byte(`"status": "done"`)) {
		t.Errorf("%s: the state of the project behind the junction was not updated through it: %s", contract, state)
	}
	requireOnlyStateFile(t, project)
	requireOnlyStateFile(t, link)
}

// Discovery from a start directory that is a junction continues from the
// junction's own parent when the directory it leads to holds no project, as
// it continues from the parent of any start directory: the parent proves that
// the entry it holds still leads to the directory that was searched.
func TestWindowsDiscoveryContinuesAboveAJunction(t *testing.T) {
	const contract = "discovery from a directory junction continues above the junction"
	base := t.TempDir()
	project := newReproProject(t, filepath.Join(base, "work"), "goal", "alpha")
	plain := filepath.Join(base, "plain")
	if err := os.Mkdir(plain, 0700); err != nil {
		t.Fatalf("create a directory without a project: %v", err)
	}
	link := filepath.Join(project, "link")
	createDirectoryJunction(t, link, plain)
	requireSelectedStateDirectory(t, contract, link, filepath.Join(project, ".mandala"))
	code, out, diagnostics := runTestCommand(link, "add", "beta")
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("%s: add from the junction returned %d, stdout %q, stderr %q", contract, code, out, diagnostics)
	}
	requireStateFileBytesContains(t, contract, batchStatePath(project), `"beta"`)
	requireAbsent(t, contract, filepath.Join(plain, ".mandala"))
	requireOnlyStateFile(t, project)
}

// A start path that leads through a junction, with the junction in the
// middle of the path, keeps the baseline behaviour: path validation does not
// resolve a junction in the middle of a path and reports the ordinary path
// failure, before any project is selected and before anything is written.
func TestWindowsStartPathThroughAJunctionKeepsTheBaselineFailure(t *testing.T) {
	const contract = "a start path through a junction keeps the baseline path failure"
	base := t.TempDir()
	project := newReproProject(t, filepath.Join(base, "project"), "goal", "alpha")
	nested := filepath.Join(project, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatalf("create a directory below the project: %v", err)
	}
	link := filepath.Join(base, "link")
	createDirectoryJunction(t, link, project)
	before, err := os.ReadFile(batchStatePath(project))
	if err != nil {
		t.Fatalf("read the state of the project: %v", err)
	}
	code, out, diagnostics := runTestCommand(filepath.Join(link, "nested"), "add", "beta")
	if code != 2 || out != "" || !strings.HasPrefix(diagnostics, "mandala: E_IO: resolve project path: ") {
		t.Fatalf("%s: add from below the junction returned %d, stdout %q, stderr %q; want exit 2, no output and the ordinary path failure",
			contract, code, out, diagnostics)
	}
	requireStateFileBytesContains(t, contract, batchStatePath(project), string(before))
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

// requireStateFileBytesContains fails the test when the state file at path
// does not contain want.
func requireStateFileBytesContains(t *testing.T, contract, path, want string) {
	t.Helper()
	state, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: read %s: %v", contract, path, err)
	}
	if !bytes.Contains(state, []byte(want)) {
		t.Errorf("%s: %s does not contain %q: %s", contract, path, want, state)
	}
}
