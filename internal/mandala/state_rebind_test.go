package mandala

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Finding csf_63f8d40e3daf9616b9c26584 (CWE-367): Save re-resolved the project
// directory by name, so the directory the load read and the directory the save
// wrote could differ. Each test rebinds the name inside the save seam, after
// the load and before the save, and then checks where the write landed.
//
// The contract allows exactly one outcome for a rebind: refused, with exit 2,
// empty stdout and the E_STATE_INVALID diagnostic that says nothing was
// written. The other project's state file and the first project's own state
// file must both keep their bytes, mode, mtime and identity, and no temporary
// file may remain in either directory.

const rebindContract = "state update replaced another project's state"

// rebindFixed is a fixed timestamp for decoy state files, so a rewrite shows
// up as an mtime change even on coarse-mtime filesystems.
var rebindFixed = time.Unix(1_700_000_000, 123_456_789)

// TestB1ProjectPathRebindSymlink moves the project's ancestor directory away
// and puts a symlink to another project's parent in its place, so the project
// path used by the load and the save now resolves to the other project.
func TestB1ProjectPathRebindSymlink(t *testing.T) {
	testProjectPathRebind(t, true)
}

// TestB1ProjectPathRebindRealDirectory is the symlink-free variant: the moved
// ancestor is replaced by a real directory holding a copy of the other
// project's state.
func TestB1ProjectPathRebindRealDirectory(t *testing.T) {
	testProjectPathRebind(t, false)
}

func testProjectPathRebind(t *testing.T, viaSymlink bool) {
	f := newRebindPair(t, "goal A", "alpha")
	if viaSymlink {
		requireSymlinks(t, f.base)
	}
	input := writeBatchFile(t, batchDocument(batchAdd("beta")))
	requireSaveRefusesRebind(t, rebindContract+" (project path rebound between load and save)", f, projectPathRebind(viaSymlink), func() (int, string, string) {
		return runBatchCommand(f.p1, "", "--file", input)
	})
}

// rebindProjectPath moves base/real to base/moved and rebinds base/real to the
// decoy, by symlink or by renaming a staged real directory into place.
func rebindProjectPath(base string, viaSymlink bool) error {
	if err := os.Rename(filepath.Join(base, "real"), filepath.Join(base, "moved")); err != nil {
		return err
	}
	if viaSymlink {
		return os.Symlink(filepath.Join(base, "decoy"), filepath.Join(base, "real"))
	}
	return os.Rename(filepath.Join(base, "stage"), filepath.Join(base, "real"))
}

// TestB2StateDirectoryEntryRebind keeps the project path and swaps only the
// .mandala directory entry for another real directory holding a copy of
// another project's state.
func TestB2StateDirectoryEntryRebind(t *testing.T) {
	testStateDirectoryRebind(t, false)
}

// TestB2StateDirectoryEntrySymlinkRejected is the control: the .mandala entry
// is replaced by a symlink to the decoy's state directory.
func TestB2StateDirectoryEntrySymlinkRejected(t *testing.T) {
	testStateDirectoryRebind(t, true)
}

func testStateDirectoryRebind(t *testing.T, viaSymlink bool) {
	f := newRebindPair(t, "goal A", "alpha")
	if viaSymlink {
		requireSymlinks(t, f.base)
	}
	input := writeBatchFile(t, batchDocument(batchAdd("beta")))
	requireSaveRefusesRebind(t, rebindContract+" (.mandala directory entry rebound between load and save)", f, stateDirectoryRebind(viaSymlink), func() (int, string, string) {
		return runBatchCommand(f.p1, "", "--file", input)
	})
}

// rebindStateDirectory moves <p1>/.mandala to <p1>/.mandala.old and puts
// another directory at the same entry: a symlink to decoyDir, or the staged
// real directory holding state.json.
func rebindStateDirectory(p1, decoyDir, stage string, viaSymlink bool) error {
	dir := filepath.Join(p1, ".mandala")
	if err := os.Rename(dir, dir+".old"); err != nil {
		return err
	}
	if viaSymlink {
		return os.Symlink(decoyDir, dir)
	}
	return os.Rename(stage, dir)
}

// rebindPair is the fixture of a rebind test: the first project, whose state
// the command reads, and a decoy project whose state must never be written.
type rebindPair struct {
	base  string
	p1    string
	decoy string
	// decoyState is the decoy project's own state file.
	decoyState string
}

// newRebindPair creates P1 under base/real/proj and the decoy project under
// base/decoy/proj. It also stages a copy of the decoy state, with a fixed
// mtime, for a rebind by a real directory: as a whole project under
// base/stage/proj, and as the content of a .mandala directory at
// base/stage/state.json.
func newRebindPair(t *testing.T, goal string, cells ...string) rebindPair {
	t.Helper()
	base := t.TempDir()
	p1 := newReproProject(t, filepath.Join(base, "real", "proj"), goal, cells...)
	decoy := newReproProject(t, filepath.Join(base, "decoy", "proj"), "goal B", "decoy-cell")
	decoyState := batchStatePath(decoy)
	fixStateMtime(t, decoyState, rebindFixed)
	copyStateFile(t, decoyState, filepath.Join(base, "stage", "proj", ".mandala", "state.json"), rebindFixed)
	copyStateFile(t, decoyState, filepath.Join(base, "stage", "state.json"), rebindFixed)
	return rebindPair{base: base, p1: p1, decoy: decoy, decoyState: decoyState}
}

// rebindVariant is one way of pointing the published project path at another
// project's state between the load and the save.
type rebindVariant struct {
	name string
	// swap performs the rebind.
	swap func(f rebindPair) error
	// staged and foreign locate the other project's state file before and
	// after the swap.
	staged, foreign func(f rebindPair) string
	// own and ownDir locate P1's own state file and .mandala directory after
	// the swap. Before it they are at their published place.
	own, ownDir func(f rebindPair) string
}

// projectPathRebind is the rebind of the ancestor of the project.
func projectPathRebind(viaSymlink bool) rebindVariant {
	own := func(f rebindPair) string {
		return filepath.Join(f.base, "moved", "proj", ".mandala", "state.json")
	}
	ownDir := func(f rebindPair) string {
		return filepath.Join(f.base, "moved", "proj", ".mandala")
	}
	if viaSymlink {
		return rebindVariant{
			name:    "base/real renamed to base/moved and replaced by a symlink to base/decoy",
			swap:    func(f rebindPair) error { return rebindProjectPath(f.base, true) },
			staged:  func(f rebindPair) string { return f.decoyState },
			foreign: func(f rebindPair) string { return f.decoyState },
			own:     own,
			ownDir:  ownDir,
		}
	}
	return rebindVariant{
		name:    "base/real renamed to base/moved and replaced by a real directory",
		swap:    func(f rebindPair) error { return rebindProjectPath(f.base, false) },
		staged:  func(f rebindPair) string { return filepath.Join(f.base, "stage", "proj", ".mandala", "state.json") },
		foreign: func(f rebindPair) string { return filepath.Join(f.base, "real", "proj", ".mandala", "state.json") },
		own:     own,
		ownDir:  ownDir,
	}
}

// stateDirectoryRebind is the rebind of the .mandala entry of the project.
func stateDirectoryRebind(viaSymlink bool) rebindVariant {
	v := rebindVariant{
		own:    func(f rebindPair) string { return filepath.Join(f.p1, ".mandala.old", "state.json") },
		ownDir: func(f rebindPair) string { return filepath.Join(f.p1, ".mandala.old") },
	}
	if viaSymlink {
		v.name = ".mandala renamed to .mandala.old and replaced by a symlink to the decoy's .mandala"
		v.swap = func(f rebindPair) error {
			return rebindStateDirectory(f.p1, filepath.Join(f.decoy, ".mandala"), "", true)
		}
		v.staged = func(f rebindPair) string { return f.decoyState }
		v.foreign = func(f rebindPair) string { return f.decoyState }
		return v
	}
	v.name = ".mandala renamed to .mandala.old and replaced by a real directory"
	v.swap = func(f rebindPair) error {
		return rebindStateDirectory(f.p1, "", filepath.Join(f.base, "stage"), false)
	}
	v.staged = func(f rebindPair) string { return filepath.Join(f.base, "stage", "state.json") }
	v.foreign = func(f rebindPair) string { return batchStatePath(f.p1) }
	return v
}

// requireSaveRefusesRebind runs command against P1 with the rebind interposed
// between the load and the save, and checks the refusal contract on every
// side.
func requireSaveRefusesRebind(t *testing.T, contract string, f rebindPair, v rebindVariant, command func() (int, string, string)) {
	t.Helper()
	refusal := stateUnconfirmedDiagnostic(t, f.p1)
	ownDirBefore := directoryIdentity(t, filepath.Join(f.p1, ".mandala"))
	own := snapshotStateFile(t, batchStatePath(f.p1))
	own.path = v.own(f)
	foreign := snapshotStateFile(t, v.staged(f))
	foreign.path = v.foreign(f)

	attempt := interposeRebind(t, func() error { return v.swap(f) })
	code, out, diagnostics := runStateReproBounded(t, contract, command)
	attempt.requirePerformed(t, contract, func() error { return v.swap(f) })

	outcome := fmt.Sprintf("exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	t.Logf("%s; %s; command outcome %s", contract, v.name, outcome)

	// The other project's state must be untouched whatever the command reports.
	foreign.requireUnchanged(t, fmt.Sprintf("%s: %s; the save followed the rebound name although the load read the first project (command outcome %s)", contract, v.name, outcome))
	requireNoStateTempFiles(t, contract+": "+v.name, filepath.Dir(foreign.path))

	// A refusal writes nothing anywhere: P1 keeps its own state file, in its
	// own .mandala directory object.
	own.requireUnchanged(t, contract+": "+v.name+"; the first project's own state changed")
	requireSameDirectory(t, contract+": "+v.name+"; the first project's own .mandala directory was replaced", v.ownDir(f), ownDirBefore)
	requireNoStateTempFiles(t, contract+": "+v.name, v.ownDir(f))

	requireStateRefusal(t, contract+": "+v.name, code, out, diagnostics, refusal)
}
