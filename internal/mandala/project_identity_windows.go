//go:build windows

package mandala

import (
	"os"
	"syscall"
)

// Windows reads the file ID of a path lazily: os.Lstat and os.Stat keep the
// path and load the ID the first time os.SameFile needs it, so an observation
// would describe whatever occupies the path at comparison time. The
// observations that project selection uses here read the identity through a
// metadata handle at once, and keep the handle until the observation is
// released, which also keeps the observed directory and its ID alive.
//
// The handles request no access, which still permits metadata queries, and
// share read, write, and delete, so a handle does not by itself conflict
// with other handles' access or sharing modes. FILE_FLAG_BACKUP_SEMANTICS
// lets directories open, and long paths use the extended prefix of the batch
// input. Links in the path components are followed as any path lookup
// follows them; only the final element differs between the two observations:
// the directory observation follows a link there, as the project directory
// and its ancestors are components of the path to the project, while the
// entry observation opens the final element itself with
// FILE_FLAG_OPEN_REPARSE_POINT, as lstat does, because the .mandala and .git
// entries are what decide the project boundary.
func init() {
	observeDirectory = func(path string) (*directoryObservation, error) {
		return observeThroughHandle(path, false)
	}
	observeEntry = func(path string) (*directoryObservation, error) {
		return observeThroughHandle(path, true)
	}
}

// observeThroughHandle is the eager observation of Windows. The caller
// releases the returned observation with close.
func observeThroughHandle(path string, entryOnly bool) (*directoryObservation, error) {
	op, flags := "stat", uint32(syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if entryOnly {
		op, flags = "lstat", flags|syscall.FILE_FLAG_OPEN_REPARSE_POINT
	}
	name, err := syscall.UTF16PtrFromString(extendedBatchPath(path))
	if err != nil {
		return nil, &os.PathError{Op: op, Path: path, Err: err}
	}
	handle, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: op, Path: path, Err: err}
	}
	file := os.NewFile(uintptr(handle), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, &os.PathError{Op: op, Path: path, Err: err}
	}
	return &directoryObservation{info: info, handle: file}, nil
}
