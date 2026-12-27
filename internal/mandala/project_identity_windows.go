//go:build windows

package mandala

import (
	"os"
	"syscall"
)

// Windows reads the file ID of a path lazily: os.Lstat keeps the path and
// loads the ID the first time os.SameFile needs it, so an observation would
// describe whatever occupies the path at comparison time. The observation
// that project selection uses here reads the identity through a metadata
// handle at once, and keeps the handle until the observation is released,
// which also keeps the observed directory and its ID alive.
//
// The handle requests no access, which still permits metadata queries, and
// shares read, write, and delete, so it does not by itself conflict with
// other handles' access or sharing modes. FILE_FLAG_OPEN_REPARSE_POINT opens
// a symbolic link, junction, or mount point at the final element itself
// instead of following it, as lstat does; links in the path components are
// followed as before. FILE_FLAG_BACKUP_SEMANTICS lets directories open, and
// long paths use the extended prefix of the batch input.
func init() {
	observeDirectory = observeDirectoryThroughHandle
}

// observeDirectoryThroughHandle is the eager directory observation of
// Windows. The caller releases the returned observation with close.
func observeDirectoryThroughHandle(path string) (*directoryObservation, error) {
	name, err := syscall.UTF16PtrFromString(extendedBatchPath(path))
	if err != nil {
		return nil, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	handle, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(handle), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	return &directoryObservation{info: info, handle: file}, nil
}
