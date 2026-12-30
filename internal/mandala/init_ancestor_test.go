package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// requireSearchOnly makes dir reachable for search only: its entries can be
// used by pathname, but the directory cannot be listed. The mode is restored
// when the test ends. Such a mode needs a file system that enforces it and a
// user that is not root. Under the safety design such a directory cannot be
// held and verified, so every operation below it is refused.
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

// searchOnlyRefusal is the diagnostic of an operation refused because an
// ancestor could not be held for verification; the open error that follows
// the prefix is the platform's own.
func searchOnlyRefusal(t *testing.T, dir string) string {
	t.Helper()
	return fmt.Sprintf("mandala: E_STATE_INVALID: %s cannot be held for verification: ", canonicalPath(t, dir))
}

// TestInitSucceedsWhenAncestorIsSearchOnly keeps its ID from the earlier
// contract, under which init below a search-only ancestor succeeded. The
// safety design requires every ancestor of the project to be held and
// verified before anything is written, and a directory that cannot be opened
// cannot be verified, so init now refuses with E_STATE_INVALID and creates
// nothing below the ancestor.
func TestInitSucceedsWhenAncestorIsSearchOnly(t *testing.T) {
	ancestor := filepath.Join(t.TempDir(), "ancestor")
	project := filepath.Join(ancestor, "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatalf("create project below ancestor: %v", err)
	}
	requireSearchOnly(t, ancestor)

	code, stdout, diagnostics := runTestCommand(project, "init", "goal")
	if code != 2 || stdout != "" || !strings.HasPrefix(diagnostics, searchOnlyRefusal(t, ancestor)) {
		t.Fatalf("init below a search-only ancestor: exit=%d stdout=%q stderr=%q, want exit 2, empty stdout and the refusal",
			code, stdout, diagnostics)
	}
	if entries, err := os.ReadDir(project); err != nil || len(entries) != 0 {
		t.Fatalf("refused init left entries in the project: %v %v", entries, err)
	}
}

// TestInitAppendsExcludeRuleWhenAncestorIsSearchOnly keeps its ID from the
// earlier contract, under which the Git ignore rule was appended for a project
// below a search-only ancestor. The target is now confirmed, ancestors
// included, before the Git exclude is touched, so the refused init leaves the
// exclude file as it was.
func TestInitAppendsExcludeRuleWhenAncestorIsSearchOnly(t *testing.T) {
	requireGit(t)
	worktree := initFixtureRepository(t, nil)
	project := filepath.Join(worktree, "nested", "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatalf("create project below worktree: %v", err)
	}
	exclude := readFixtureExclude(t, project)
	requireSearchOnly(t, worktree)

	err := Init(project, newInitState(t))
	var refusal *Problem
	if !errors.As(err, &refusal) || refusal.Code != "E_STATE_INVALID" {
		t.Fatalf("Init below a search-only ancestor must refuse with E_STATE_INVALID, got %v", err)
	}
	requireExcludeUnchanged(t, project, exclude)
	if _, err := os.Stat(filepath.Join(project, ".mandala")); !os.IsNotExist(err) {
		t.Fatalf("refused init created a project boundary: %v", err)
	}
}

// requireExcludeUnchanged requires that the exclude file Git consults for root
// still has the presence and bytes it had in before.
func requireExcludeUnchanged(t *testing.T, root string, before excludeSnapshot) {
	t.Helper()
	path := fixtureExcludePath(t, root)
	content, err := os.ReadFile(path)
	switch {
	case !before.present:
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("exclude file %s was created by a refused init: %q, %v", path, content, err)
		}
	case err != nil:
		t.Errorf("read exclude file %s: %v", path, err)
	case string(content) != string(before.content):
		t.Errorf("exclude file %s was rewritten by a refused init: before %q, after %q", path, before.content, content)
	}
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
