package mandala

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The temporary state file is created, written, synced, closed and only then
// published. Two properties of that sequence are pinned here.
//
//   - The identity that the publication compares against is the identity of
//     the synced file, never the one a new empty file reports: on macOS exFAT
//     and FAT32 the inode number of a new file is provisional until the first
//     write, which made every init and every save fail there.
//   - A temporary file that is swapped between its sync and its publication
//     is refused: the state stays what it was, and neither the decoy nor any
//     other file is removed in its place.

// provisionalFileIdentity describes a file under an identity that matches no
// other file, as os.SameFile accepts only the identities the os package
// creates itself.
type provisionalFileIdentity struct {
	os.FileInfo
}

// withProvisionalNewFileIdentity makes every identity read from an empty new
// file match nothing, as the provisional inode number of a new file does on
// macOS exFAT and FAT32. Once the file holds data its real identity is
// reported.
func withProvisionalNewFileIdentity(t *testing.T) {
	t.Helper()
	original := temporaryStateIdentity
	temporaryStateIdentity = func(f *os.File) (os.FileInfo, error) {
		info, err := original(f)
		if err != nil {
			return nil, err
		}
		if info.Size() == 0 {
			return provisionalFileIdentity{info}, nil
		}
		return info, nil
	}
	t.Cleanup(func() { temporaryStateIdentity = original })
}

// withBeforeStatePublication runs hook between the close of the synced
// temporary state file and the confirmation of its identity.
func withBeforeStatePublication(t *testing.T, hook func(dir *os.Root, name string) error) {
	t.Helper()
	original := beforeStatePublication
	beforeStatePublication = hook
	t.Cleanup(func() { beforeStatePublication = original })
}

// swapTemporaryState moves the synced temporary state file aside and puts a
// decoy under its name, as a writer with access to .mandala could do between
// the sync and the publication.
func swapTemporaryState(dir *os.Root, name string) error {
	if err := dir.Rename(name, movedTemporaryStateName(name)); err != nil {
		return err
	}
	return dir.WriteFile(name, []byte("decoy state\n"), 0600)
}

func movedTemporaryStateName(name string) string {
	return name + "-moved"
}

// saveCommands are the commands that share the save path of writeState.
var stateSaveCommands = []struct {
	name  string
	args  []string
	batch bool
}{
	{name: "add", args: []string{"add", "gamma"}},
	{name: "mark", args: []string{"mark", "beta", "done"}},
	{name: "done", args: []string{"done", "beta"}},
	{name: "batch apply", args: nil, batch: true},
}

func runStateSaveCommand(command int, root, input string) (int, string, string) {
	if stateSaveCommands[command].batch {
		return runBatchCommand(root, "", "--file", input)
	}
	return runTestCommand(root, stateSaveCommands[command].args...)
}

// TestStateCommandsSucceedWhenNewFileIdentityIsProvisional is the regression
// of the exFAT and FAT32 failure: no command may depend on the identity a new
// empty file reports.
func TestStateCommandsSucceedWhenNewFileIdentityIsProvisional(t *testing.T) {
	const contract = "provisional new file identity"
	withProvisionalNewFileIdentity(t)

	t.Run("init", func(t *testing.T) {
		root := t.TempDir()
		code, out, diagnostics := runTestCommand(root, "init", "goal A")
		if code != 0 || out != "" || diagnostics != "" {
			t.Fatalf("%s: init: exit=%d stdout=%q stderr=%q", contract, code, out, diagnostics)
		}
		requireOnlyStateFile(t, root)
	})

	input := writeBatchFile(t, batchDocument(batchAdd("gamma")))
	for index := range stateSaveCommands {
		command := stateSaveCommands[index]
		t.Run(command.name, func(t *testing.T) {
			root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "goal A", "alpha", "beta")
			before := readBatchState(t, root)
			code, out, diagnostics := runStateSaveCommand(index, root, input)
			if code != 0 || out != "" || diagnostics != "" {
				t.Fatalf("%s: %s: exit=%d stdout=%q stderr=%q", contract, command.name, code, out, diagnostics)
			}
			if after := readBatchState(t, root); bytes.Equal(after, before) {
				t.Fatalf("%s: %s did not save a new state", contract, command.name)
			}
			requireNoStateTempFiles(t, contract, filepath.Join(root, ".mandala"))
		})
	}
}

// TestInitRefusesSwappedTemporaryStateBeforePublication checks that init
// publishes nothing when the temporary state file is swapped after its sync.
func TestInitRefusesSwappedTemporaryStateBeforePublication(t *testing.T) {
	root := t.TempDir()
	var temp string
	withBeforeStatePublication(t, func(dir *os.Root, name string) error {
		temp = filepath.Join(dir.Name(), name)
		return swapTemporaryState(dir, name)
	})

	err := initProject(root, newInitState(t), initHooks{})

	requireInitDiagnostic(t, err, "mandala: E_STATE_INVALID: temporary state changed before publication\n")
	if temp == "" {
		t.Fatal("the hook did not run")
	}
	requireDecoyAndMovedTemporaryState(t, temp)
	if _, err := os.Lstat(batchStatePath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("init published a state: %v", err)
	}
}

// TestStateSaveRefusesSwappedTemporaryStateBeforePublication checks, for every
// command that saves, that a temporary state file swapped after its sync is
// refused and that the published state stays what it was.
func TestStateSaveRefusesSwappedTemporaryStateBeforePublication(t *testing.T) {
	const contract = "temporary state swapped before publication"
	input := writeBatchFile(t, batchDocument(batchAdd("gamma")))
	for index := range stateSaveCommands {
		command := stateSaveCommands[index]
		t.Run(command.name, func(t *testing.T) {
			root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "goal A", "alpha", "beta")
			before := snapshotStateFile(t, batchStatePath(root))
			var temp string
			withBeforeStatePublication(t, func(dir *os.Root, name string) error {
				temp = filepath.Join(dir.Name(), name)
				return swapTemporaryState(dir, name)
			})

			code, out, diagnostics := runStateSaveCommand(index, root, input)

			requireStateRefusal(t, contract, code, out, diagnostics, "mandala: E_STATE_INVALID: temporary state changed before publication\n")
			before.requireUnchanged(t, contract)
			if temp == "" {
				t.Fatal("the hook did not run")
			}
			requireDecoyAndMovedTemporaryState(t, temp, "state.json")
		})
	}
}

// requireDecoyAndMovedTemporaryState checks that the decoy put under the
// temporary name is still there: it is not the file the command wrote, so the
// command must not remove it. Apart from the decoy, the moved original and the
// names in others, the directory holds nothing.
func requireDecoyAndMovedTemporaryState(t *testing.T, temp string, others ...string) {
	t.Helper()
	requireStateFileBytes(t, "swapped temporary state", temp, []byte("decoy state\n"))
	if info, err := os.Lstat(movedTemporaryStateName(temp)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("the moved temporary state file is gone or empty: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(temp))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := append([]string{filepath.Base(temp), filepath.Base(movedTemporaryStateName(temp))}, others...)
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("%s holds %v, want exactly %v", filepath.Dir(temp), names, want)
	}
}

// TestInitRemovesTemporaryStateWhenIdentityIsUnavailable checks that an
// init which cannot take the identity of its synced temporary file removes
// that file anyway, through the handle that created it, and publishes
// nothing.
func TestInitRemovesTemporaryStateWhenIdentityIsUnavailable(t *testing.T) {
	root := t.TempDir()
	unavailable := errors.New("identity unavailable")
	original := temporaryStateIdentity
	temporaryStateIdentity = func(*os.File) (os.FileInfo, error) { return nil, unavailable }
	t.Cleanup(func() { temporaryStateIdentity = original })

	err := initProject(root, newInitState(t), initHooks{})

	requireInitDiagnostic(t, err, "mandala: E_IO: inspect temporary state: identity unavailable\n")
	requireNoInitPublication(t, root)
}
