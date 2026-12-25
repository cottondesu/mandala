package mandala

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// requireSearchOnly makes dir reachable for search only: its entries can be
// used by pathname, but the directory cannot be listed. The mode is restored
// when the test ends. Such a mode needs a file system that enforces it and a
// user that is not root.
func requireSearchOnly(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix file permissions and a non-root user")
	}
	if err := os.Chmod(dir, 0111); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); !errors.Is(err, os.ErrPermission) {
		t.Skipf("%s stays readable, so mode 0111 is not enforced here: %v", dir, err)
	}
}

// TestInitSucceedsWhenAncestorIsSearchOnly pins that init needs search
// permission on the ancestors of the project and nothing more. Listing an
// ancestor is no part of initializing, so an ancestor without read
// permission is not a refusal.
func TestInitSucceedsWhenAncestorIsSearchOnly(t *testing.T) {
	ancestor := filepath.Join(t.TempDir(), "ancestor")
	project := filepath.Join(ancestor, "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatalf("create project below ancestor: %v", err)
	}
	requireSearchOnly(t, ancestor)

	code, stdout, diagnostics := runTestCommand(project, "init", "goal")
	if code != 0 || stdout != "" || diagnostics != "" {
		t.Fatalf("init below a search-only ancestor: exit=%d stdout=%q stderr=%q, want exit 0 and empty streams",
			code, stdout, diagnostics)
	}
	requireStateExists(t, project)
	requireOnlyStateFile(t, project)
}

// TestInitAppendsExcludeRuleWhenAncestorIsSearchOnly pins the same for the
// Git phase: the worktree that holds the project is found and verified
// through the project and by pathname, without listing the worktree.
func TestInitAppendsExcludeRuleWhenAncestorIsSearchOnly(t *testing.T) {
	requireGit(t)
	worktree := initFixtureRepository(t, nil)
	project := filepath.Join(worktree, "nested", "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatalf("create project below worktree: %v", err)
	}
	exclude := readFixtureExclude(t, project)
	requireSearchOnly(t, worktree)

	initLegitimateProject(t, project)
	requireExcludeRuleAppended(t, project, exclude)
}

// TestInitRefusesBelowExistingProjectBoundary pins the refusal of a project
// below an existing .mandala boundary, one level down and further: the error
// code, the message and the exit code are part of that refusal, and init
// creates nothing below the boundary.
func TestInitRefusesBelowExistingProjectBoundary(t *testing.T) {
	const want = "cannot initialize below an existing .mandala boundary"
	for _, name := range []string{"child", "grandchild"} {
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "parent")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatalf("create parent: %v", err)
			}
			if err := Init(parent, newTestState(t)); err != nil {
				t.Fatalf("init parent: %v", err)
			}
			project := filepath.Join(parent, "sub")
			if name == "grandchild" {
				project = filepath.Join(project, "deeper")
			}
			if err := os.MkdirAll(project, 0700); err != nil {
				t.Fatalf("create project below the boundary: %v", err)
			}

			err := Init(project, newTestState(t))
			var refusal *Problem
			if !errors.As(err, &refusal) || refusal.Code != "E_STATE_INVALID" {
				t.Fatalf("Init below a boundary must refuse with E_STATE_INVALID, got %v", err)
			}
			if refusal.Message != want {
				t.Fatalf("boundary message changed:\n got %q\nwant %q", refusal.Message, want)
			}

			code, stdout, diagnostics := runTestCommand(project, "init", "goal")
			if code != 2 || stdout != "" || diagnostics != "mandala: E_STATE_INVALID: "+want+"\n" {
				t.Fatalf("init below a boundary: exit=%d stdout=%q stderr=%q, want exit 2, empty stdout and the one diagnostic",
					code, stdout, diagnostics)
			}
			entries, err := os.ReadDir(project)
			if err != nil || len(entries) != 0 {
				t.Fatalf("init below a boundary left entries in the project: %v %v", entries, err)
			}
			requireStateExists(t, parent)
		})
	}
}
