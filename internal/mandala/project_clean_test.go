package mandala

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestCleanRemovesEmptyProjectDirectoryThroughPinnedHandle checks that clean
// removes state.json only through the state directory handle it opened and
// keeps the empty .mandala boundary in place. The handles follow the directory
// objects, so a project path renamed away during the run does not send the
// removal elsewhere. A .mandala entry that was replaced during the run is
// compared with the state directory that was read before
// the first removal, so the refusal leaves the state file in place.
func TestCleanRemovesEmptyProjectDirectoryThroughPinnedHandle(t *testing.T) {
	const contract = "clean removed a directory through a name"

	t.Run("normal clean", func(t *testing.T) {
		root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "clean", "alpha")
		code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
			return runTestCommand(root, "clean")
		})
		requireCleanAtOrigin(t, contract, root, code, out, diagnostics)
	})

	t.Run("project path renamed away during the run", func(t *testing.T) {
		base := t.TempDir()
		root := newReproProject(t, filepath.Join(base, "real", "proj"), "clean", "alpha")
		decoy := newReproProject(t, filepath.Join(base, "decoy", "proj"), "goal B", "decoy-cell")
		foreign := snapshotStateFile(t, batchStatePath(decoy))
		moved := filepath.Join(base, "moved")
		swap := func(s *stateFixtureSwap) error {
			_, err := s.move(filepath.Join(base, "real"), moved)
			return err
		}
		code, out, diagnostics, attempt := cleanWithSwapAtLoad(t, contract, root, swap)
		if !attempt.requirePerformed(t, contract, func() {
			requireCleanAtOrigin(t, contract, root, code, out, diagnostics)
			requireUnmovedForeignState(t, contract, foreign, foreign)
		}) {
			return
		}
		if code != 0 || out != "" || diagnostics != "" {
			t.Fatalf("clean: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
		}
		// The removal follows the directory objects the command opened: the
		// state file is gone from the moved project and its empty boundary
		// stays there; nothing is removed through the vacated name.
		requireEmptyBoundary(t, contract, filepath.Join(moved, "proj"))
		requireAbsent(t, contract, filepath.Join(base, "real"))
	})

	t.Run(".mandala entry replaced during the run", func(t *testing.T) {
		base := t.TempDir()
		p1 := newReproProject(t, filepath.Join(base, "proj"), "goal A", "alpha")
		pinnedDir := filepath.Join(p1, ".mandala")
		pinnedDirBefore := directoryIdentity(t, pinnedDir)
		pinnedBefore := snapshotStateFile(t, batchStatePath(p1))
		decoy := newReproProject(t, filepath.Join(base, "decoy"), "goal B", "decoy-cell")
		fixStateMtime(t, batchStatePath(decoy), rebindFixed)
		copyStateFile(t, batchStatePath(decoy), filepath.Join(base, "stage", "state.json"), rebindFixed)
		staged := snapshotStateFile(t, filepath.Join(base, "stage", "state.json"))
		decoyBefore := snapshotStateFile(t, batchStatePath(decoy))
		stage := filepath.Join(base, "stage")
		swap := func(s *stateFixtureSwap) error {
			return rebindStateDirectory(s, p1, "", stage, false)
		}
		code, out, diagnostics, attempt := cleanWithSwapAtLoad(t, contract, p1, swap)
		if !attempt.requirePerformed(t, contract, func() {
			requireCleanAtOrigin(t, contract, p1, code, out, diagnostics)
			requireUnmovedForeignState(t, contract, staged, decoyBefore)
		}) {
			return
		}

		// The .mandala entry no longer leads to the directory that was read.
		// clean compares the live entry with the state directory it holds
		// before it removes anything, so it refuses with the existing
		// diagnostic and the refusal comes before the first removal.
		requireStateRefusal(t, contract, code, out, diagnostics, "mandala: E_STATE_INVALID: project directory changed during cleanup\n")
		// The replacement directory keeps its state file, and nothing else.
		foreign := staged
		foreign.path = batchStatePath(p1)
		requireUnmovedForeignState(t, contract, foreign, decoyBefore)
		requireOnlyStateFile(t, p1)
		// The state directory that was read keeps its own state file, with its
		// bytes, mode, mtime and identity, in its own directory object.
		pinned := pinnedBefore
		pinned.path = filepath.Join(p1, ".mandala.old", "state.json")
		pinned.requireUnchanged(t, contract+"; clean removed the state file from the directory it had read")
		requireSameDirectory(t, contract+"; the state directory that was read was replaced", filepath.Join(p1, ".mandala.old"), pinnedDirBefore)
		requireNoStateTempFiles(t, contract, filepath.Join(p1, ".mandala.old"))
		requireDirEntries(t, contract, filepath.Join(p1, ".mandala.old"), []string{"state.json"})
		requireDirEntries(t, contract, p1, []string{".mandala", ".mandala.old"})
	})
}

// TestCleanRefusesAChangedBoundaryAfterRemovingState protects the second
// confirmation of clean: after state.json was removed through the held state
// directory and before the command reports success. A .mandala entry that
// changed in that interval is refused with the same diagnostic, and the
// directory that took the entry's name is left alone. The state file has
// already been removed from the directory that was read at that point, which
// is the outcome the second confirmation limits.
func TestCleanRefusesAChangedBoundaryAfterRemovingState(t *testing.T) {
	const contract = "clean removed a directory through a name after the state file was removed"
	base := t.TempDir()
	p1 := newReproProject(t, filepath.Join(base, "proj"), "goal A", "alpha")
	// The directory that takes the entry's name is empty, like a state
	// directory whose state file was removed.
	decoy := filepath.Join(base, "decoy")
	if err := os.Mkdir(decoy, 0700); err != nil {
		t.Fatalf("create the decoy boundary: %v", err)
	}
	moved := filepath.Join(p1, ".mandala.old")
	var swap stateFixtureSwap
	var swapErr error
	afterStateRemoval = func(*project) {
		if aside, err := swap.move(filepath.Join(p1, ".mandala"), moved); aside {
			swapErr = swap.replace(decoy, filepath.Join(p1, ".mandala"))
		} else {
			swapErr = err
		}
	}
	t.Cleanup(func() { afterStateRemoval = nil })
	code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
		return runTestCommand(p1, "clean")
	})
	swap.requireSwapSucceeded(t, contract, swapErr, func() {
		// The move was refused: nothing was swapped and clean ran on the
		// boundary it had read.
		requireCleanAtOrigin(t, contract, p1, code, out, diagnostics)
	})
	if swap.refusal != nil {
		return
	}

	requireStateRefusal(t, contract, code, out, diagnostics, "mandala: E_STATE_INVALID: project directory changed during cleanup\n")
	// The directory that took the entry's name was not removed and keeps
	// its own (empty) content.
	requireDirEntries(t, contract, filepath.Join(p1, ".mandala"), nil)
	// The state directory that was read lost its state file through the
	// handle clean held, and nothing else.
	requireDirEntries(t, contract, moved, nil)
	requireNoStateTempFiles(t, contract, moved)
	requireDirEntries(t, contract, p1, []string{".mandala", ".mandala.old"})
}

// requireCleanAtOrigin requires that clean succeeded and left the project
// with an empty .mandala boundary: only state.json is removed (OD-1).
func requireCleanAtOrigin(t *testing.T, contract, root string, code int, out, diagnostics string) {
	t.Helper()
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("clean: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
	requireEmptyBoundary(t, contract, root)
}

// requireEmptyBoundary requires that root holds a .mandala directory without
// entries: the boundary stays after clean and its state file is gone.
func requireEmptyBoundary(t *testing.T, contract, root string) {
	t.Helper()
	boundary := filepath.Join(root, ".mandala")
	info, err := os.Lstat(boundary)
	if err != nil || !info.IsDir() {
		t.Errorf("%s: %s is not a kept directory (info = %v, err = %v)", contract, boundary, info, err)
		return
	}
	requireDirEntries(t, contract, boundary, nil)
}

// cleanWithSwapAtLoad runs `clean` in root with swap performed at the state
// read, after the project handles are open and before anything is removed. It
// returns the command's outcome and the attempted move.
func cleanWithSwapAtLoad(t *testing.T, contract, root string, swap func(*stateFixtureSwap) error) (int, string, string, *stateRebindAttempt) {
	t.Helper()
	attempt := &stateRebindAttempt{}
	withStateOpenHook(t, func(*os.Root) error {
		return attempt.perform(swap)
	})
	code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
		return runTestCommand(root, "clean")
	})
	return code, out, diagnostics, attempt
}

// requireAbsent fails the test when path exists.
func requireAbsent(t *testing.T, contract, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %s still exists (err = %v)", contract, path, err)
	}
}

// requireDirEntries fails the test when dir does not hold exactly the want
// entry names.
func requireDirEntries(t *testing.T, contract, dir string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("%s: read %s: %v", contract, dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Errorf("%s: %s holds %v, want %v", contract, dir, names, want)
	}
}
