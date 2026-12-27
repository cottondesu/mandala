package mandala

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A directory observation reports the entity that was at the path when the
// path was observed. The identity is read eagerly, so a directory placed at
// the same path later is a different entity: the selection compares against
// the entity it observed, not against whatever the path leads to at the time
// of the comparison. On Windows the identity comes from a metadata handle
// that stays open until the comparison; reverting the observation to a lazy
// os.Lstat makes this test fail there, because the identity would then be
// loaded from the path after the observed directory had been replaced.
func TestProjectObservationKeepsTheObservedDirectoryIdentity(t *testing.T) {
	const contract = "a directory observation keeps the identity it observed"
	base := t.TempDir()
	observedPath := filepath.Join(base, "observed")
	if err := os.Mkdir(observedPath, 0700); err != nil {
		t.Fatalf("create observed directory: %v", err)
	}
	observation, err := observeDirectory(observedPath)
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, observedPath, err)
	}
	t.Cleanup(observation.close)
	if !isPlainDirectory(observation.info) {
		t.Fatalf("%s: %s was observed as %v, want a plain directory",
			contract, observedPath, observation.info.Mode())
	}
	movedPath := filepath.Join(base, "moved")
	swap := &stateFixtureSwap{}
	moved, moveErr := swap.move(observedPath, movedPath)
	unmoved := func() {
		requireAbsent(t, contract, movedPath)
		requireSameDirectory(t, contract, observedPath, observation.info)
	}
	if !moved {
		// The operating system refused to move the observed directory. A
		// refused move proves nothing about the observation: show that
		// nothing moved, release the observation, and let the control repeat
		// the move without it.
		unmoved()
		observation.close()
	}
	swap.requireSwapSucceeded(t, contract, moveErr, unmoved)
	if err := os.Mkdir(observedPath, 0700); err != nil {
		t.Fatalf("%s: place a new directory at %s: %v", contract, observedPath, err)
	}
	replacement, err := observeDirectory(observedPath)
	if err != nil {
		t.Fatalf("%s: observe the directory placed at %s: %v", contract, observedPath, err)
	}
	t.Cleanup(replacement.close)
	if os.SameFile(observation.info, replacement.info) {
		t.Fatalf("%s: the observation of %s followed the directory placed there after the observed one moved away",
			contract, observedPath)
	}
	requireSameDirectory(t, contract, movedPath, observation.info)
	observation.close()
	observation.close()
	if !observation.released {
		t.Fatalf("%s: closing the observation did not release it", contract)
	}
}

// The two observations differ only at the final element. The directory
// observation follows a symbolic link there: the project directory, an
// override and the ancestors of a start directory are components of the path
// to the project and are followed to the directory they lead to, on Windows
// for a junction as well. The entry observation reports the link itself, so
// the selection treats a .mandala or .git entry that is a link as what it is
// instead of following it. Links in the path leading to an entry are followed
// by both.
func TestProjectObservationFollowsDirectoriesAndDescribesEntries(t *testing.T) {
	const contract = "directory observations follow the final element and entry observations do not"
	base := t.TempDir()
	requireSymlinks(t, base)
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(filepath.Join(target, "nested"), 0700); err != nil {
		t.Fatalf("create target: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("create symbolic link: %v", err)
	}
	targetObservation, err := observeDirectory(target)
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, target, err)
	}
	t.Cleanup(targetObservation.close)
	followed, err := observeDirectory(link)
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, link, err)
	}
	t.Cleanup(followed.close)
	if !isPlainDirectory(followed.info) || !os.SameFile(targetObservation.info, followed.info) {
		t.Errorf("%s: the symbolic link %s was observed as a directory as %v; want the directory it leads to",
			contract, link, followed.info.Mode())
	}
	entry, err := observeEntry(link)
	if err != nil {
		t.Fatalf("%s: observe the entry %s: %v", contract, link, err)
	}
	t.Cleanup(entry.close)
	if isPlainDirectory(entry.info) {
		t.Errorf("%s: the entry observation of the symbolic link %s reported a plain directory", contract, link)
	}
	if entry.info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s: the entry observation of the symbolic link %s reported %v, want a symbolic link",
			contract, link, entry.info.Mode())
	}
	// Links in the path components are followed by both observations.
	direct, err := observeDirectory(filepath.Join(target, "nested"))
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, filepath.Join(target, "nested"), err)
	}
	t.Cleanup(direct.close)
	through, err := observeDirectory(filepath.Join(link, "nested"))
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, filepath.Join(link, "nested"), err)
	}
	t.Cleanup(through.close)
	if !os.SameFile(direct.info, through.info) || !isPlainDirectory(through.info) {
		t.Errorf("%s: the path to the directory through %s was not followed (%v)", contract, link, through.info.Mode())
	}
	entryDirect, err := observeEntry(filepath.Join(target, "nested"))
	if err != nil {
		t.Fatalf("%s: observe the entry %s: %v", contract, filepath.Join(target, "nested"), err)
	}
	t.Cleanup(entryDirect.close)
	entryThrough, err := observeEntry(filepath.Join(link, "nested"))
	if err != nil {
		t.Fatalf("%s: observe the entry %s: %v", contract, filepath.Join(link, "nested"), err)
	}
	t.Cleanup(entryThrough.close)
	if !os.SameFile(entryDirect.info, entryThrough.info) || !isPlainDirectory(entryThrough.info) {
		t.Errorf("%s: the path to the entry through %s was not followed (%v)", contract, link, entryThrough.info.Mode())
	}
}

// A failed observation reports the cause and releases what it opened.
func TestProjectObservationReportsMissingDirectories(t *testing.T) {
	const contract = "a directory observation fails closed"
	base := t.TempDir()
	for name, observe := range map[string]func(string) (*directoryObservation, error){
		"directory": observeDirectory, "entry": observeEntry,
	} {
		_, err := observe(filepath.Join(base, "missing"))
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the %s observation of a missing path returned %v, want a not-exist error", contract, name, err)
		}
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, observe := range map[string]func(string) (*directoryObservation, error){
		"directory": observeDirectory, "entry": observeEntry,
	} {
		observation, err := observe(file)
		if err != nil {
			t.Fatalf("%s: %s observation of %s: %v", contract, name, file, err)
		}
		t.Cleanup(observation.close)
		if isPlainDirectory(observation.info) {
			t.Errorf("%s: the regular file %s was observed as a plain directory by the %s observation", contract, file, name)
		}
	}
}
