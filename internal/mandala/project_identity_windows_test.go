//go:build windows

package mandala

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// On Windows the file identifier reported by os.Lstat is loaded from the path
// at the time of the comparison, so it describes whatever is at the path
// then. The selection observes through a metadata handle instead: the
// identity is read from the handle when the path is observed, and the handle
// stays open until the comparison. This test fails when the observation falls
// back to os.Lstat. The identity itself is checked by
// TestProjectObservationKeepsTheObservedDirectoryIdentity, which observes a
// directory, moves it away while it is observed and places another directory
// at its path.
func TestProjectObservationOnWindowsReadsItsIdentityThroughAHandle(t *testing.T) {
	const contract = "a directory observation on Windows reads its identity through a handle"
	path := filepath.Join(t.TempDir(), "observed")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatalf("create observed directory: %v", err)
	}
	observation, err := observeDirectory(path)
	if err != nil {
		t.Fatalf("%s: observe %s: %v", contract, path, err)
	}
	t.Cleanup(observation.close)
	if observation.handle == nil {
		t.Fatalf("%s: the observation of %s holds no metadata handle", contract, path)
	}
	if !isPlainDirectory(observation.info) {
		t.Fatalf("%s: %s was observed as %v, want a plain directory",
			contract, path, observation.info.Mode())
	}
	throughHandle, err := observation.handle.Stat()
	if err != nil {
		t.Fatalf("%s: read the identity through the metadata handle: %v", contract, err)
	}
	if !os.SameFile(observation.info, throughHandle) {
		t.Fatalf("%s: the observed identity is not the one the metadata handle reports", contract)
	}
	observation.close()
	if _, err := observation.handle.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("%s: the metadata handle of %s answered %v after the observation was released, want a closed handle",
			contract, path, err)
	}
}
