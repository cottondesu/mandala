package mandala

import (
	"os"
	"path/filepath"
	"testing"
)

// The binding of a Git layout compares two records that Git reports with the
// marker directory init found: the Git directory and the common directory.
// Both comparisons are needed. A layout in which only the common directory
// names the marker is not a verified layout, even though that single
// comparison succeeds (review mutant M6b removed the Git-directory comparison
// without a test failing).

// TestGitExcludeBindingRequiresTheGitDirectoryToBeTheMarker is the
// differential for the Git-directory side. In the first two rows exactly one
// of the two records names the marker directory; only the third row, where
// both do, is verified. The directories are plain ones, so the test needs no
// Git executable and runs on every platform.
func TestGitExcludeBindingRequiresTheGitDirectoryToBeTheMarker(t *testing.T) {
	project := t.TempDir()
	markerDirectory := filepath.Join(project, ".git")
	if err := os.Mkdir(markerDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	otherDirectory := filepath.Join(t.TempDir(), "other")
	if err := os.Mkdir(otherDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	proj, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proj.Close() })
	marker, err := findGitMarker(proj, project)
	if err != nil || marker == nil {
		t.Fatalf("find Git marker of %s: %v, marker=%v", project, err, marker)
	}

	tests := []struct {
		name            string
		gitDirectory    string
		commonDirectory string
		verified        bool
	}{
		{name: "Git directory differs from the marker", gitDirectory: otherDirectory, commonDirectory: markerDirectory, verified: false},
		{name: "common directory differs from the marker", gitDirectory: markerDirectory, commonDirectory: otherDirectory, verified: false},
		{name: "both records name the marker", gitDirectory: markerDirectory, commonDirectory: markerDirectory, verified: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repository, verified, err := bindGitExcludeRepository(marker, test.gitDirectory, test.commonDirectory)
			if err != nil {
				t.Fatalf("bindGitExcludeRepository(%q, %q): %v", test.gitDirectory, test.commonDirectory, err)
			}
			if repository != nil {
				defer repository.close()
			}
			if verified != test.verified {
				t.Fatalf("layout with Git directory %q and common directory %q: verified=%t, want %t",
					test.gitDirectory, test.commonDirectory, verified, test.verified)
			}
			if test.verified && repository == nil {
				t.Fatal("a verified layout returned no repository handle")
			}
			if !test.verified && repository != nil {
				t.Error("an unverified layout returned a repository handle")
			}
		})
	}
}

// TestInitWritesNoGitMetadataWhenOnlyTheCommonDirectoryMatchesTheMarker
// runs the same differential through init. The Git phase receives a Git
// directory record that names another repository while the common directory
// record still names the marker; such a pair is what an unregistered layout
// or a replaced Git executable could report. Under the omission variant init
// succeeds with the notice and under the refusal variant it refuses, and in
// both cases neither exclude file is touched.
func TestInitWritesNoGitMetadataWhenOnlyTheCommonDirectoryMatchesTheMarker(t *testing.T) {
	requireGit(t)
	original := runGit
	t.Cleanup(func() { runGit = original })

	tests := []struct {
		name     string
		decision gitExcludeLayoutDecision
	}{
		{name: "omission variant", decision: gitExcludeLayoutOmit},
		{name: "refusal variant", decision: gitExcludeLayoutRefuse},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			selectGitExcludeLayoutVariant(t, test.decision)
			root := initFixtureRepository(t, nil)
			foreign := initFixtureRepository(t, nil)
			foreignGitDirectory := filepath.Join(foreign, ".git")
			excludePath := fixtureExcludePath(t, root)
			foreignExcludePath := fixtureExcludePath(t, foreign)
			before, err := os.ReadFile(excludePath)
			if err != nil {
				t.Fatal(err)
			}
			foreignBefore, err := os.ReadFile(foreignExcludePath)
			if err != nil {
				t.Fatal(err)
			}
			runGit = func(path, directory string, args ...string) (gitCommandResult, error) {
				result, err := original(path, directory, args...)
				if err != nil || len(args) != 3 || args[0] != "rev-parse" || args[1] != "--path-format=absolute" || args[2] != "--absolute-git-dir" {
					return result, err
				}
				result.stdout = foreignGitDirectory + "\n"
				return result, nil
			}

			code, stdout, diagnostics := runTestCommand(root, "init", "goal")

			for path, want := range map[string][]byte{excludePath: before, foreignExcludePath: foreignBefore} {
				after, err := os.ReadFile(path)
				if err != nil || string(after) != string(want) {
					t.Errorf("%s: exclude file changed: %q, %v; want %q", path, after, err, want)
				}
			}
			if test.decision == gitExcludeLayoutOmit {
				if code != 0 || stdout != "" {
					t.Errorf("init: exit=%d, stdout=%q; want 0 and empty stdout; stderr=%q", code, stdout, diagnostics)
				}
				if want := expectedOmissionNotice(reportedCommonDirectory(t, root)) + "\n"; diagnostics != want {
					t.Errorf("notice changed:\n got %q\nwant %q", diagnostics, want)
				}
				if !stateFilePresent(root) {
					t.Errorf("init did not create %s", gitStatePath)
				}
				return
			}
			if want := "mandala: E_IO: " + expectedRefusal(reportedCommonDirectory(t, root)) + "\n"; code != 2 || stdout != "" || diagnostics != want {
				t.Errorf("init: exit=%d, stdout=%q, stderr=%q; want 2, empty stdout and %q", code, stdout, diagnostics, want)
			}
			if stateFilePresent(root) {
				t.Errorf("init created %s although it refused", gitStatePath)
			}
		})
	}
}
