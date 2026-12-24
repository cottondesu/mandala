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
