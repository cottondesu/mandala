//go:build windows

package mandala

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// On Windows the file identifier reported by os.Lstat and os.Stat is loaded
// from the path at the time of the comparison, so it describes whatever is at
// the path then. The selection observes through a metadata handle instead:
// the identity is read from the handle when the path is observed, and the
// handle stays open until the comparison. This test fails when either
// observation falls back to os.Lstat or os.Stat. The identity itself is
// checked by TestProjectObservationKeepsTheObservedDirectoryIdentity, which
// observes a directory, moves it away while it is observed and places
// another directory at its path; the followed final element is checked by
// TestProjectObservationFollowsDirectoriesAndDescribesEntries.
func TestProjectObservationOnWindowsReadsItsIdentityThroughAHandle(t *testing.T) {
	const contract = "an observation on Windows reads its identity through a handle"
	path := filepath.Join(t.TempDir(), "observed")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatalf("create observed directory: %v", err)
	}
	for name, observe := range map[string]func(string) (*directoryObservation, error){
		"directory": observeDirectory,
		"entry":     observeEntry,
	} {
		observation, err := observe(path)
		if err != nil {
			t.Fatalf("%s: %s observation of %s: %v", contract, name, path, err)
		}
		t.Cleanup(observation.close)
		if observation.handle == nil {
			t.Fatalf("%s: the %s observation of %s holds no metadata handle", contract, name, path)
		}
		if !isPlainDirectory(observation.info) {
			t.Fatalf("%s: the %s observation of %s reported %v, want a plain directory",
				contract, name, path, observation.info.Mode())
		}
		throughHandle, err := observation.handle.Stat()
		if err != nil {
			t.Fatalf("%s: read the identity through the metadata handle: %v", contract, err)
		}
		if !os.SameFile(observation.info, throughHandle) {
			t.Fatalf("%s: the %s observation of %s is not the identity the metadata handle reports", contract, name, path)
		}
		observation.close()
		if _, err := observation.handle.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("%s: the metadata handle of the %s observation of %s answered %v after the observation was released, want a closed handle",
				contract, name, path, err)
		}
	}
}
