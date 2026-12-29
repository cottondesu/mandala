package mandala

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// isPlainDirectory reports whether info describes a directory that is not a
// link: no symbolic link and no junction or other reparse point that os
// reports as irregular.
func isPlainDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

// openDirectoryIdentity opens path by name and returns the identity seen
// through the opened handle. The handle is not retained.
func openDirectoryIdentity(path string) (os.FileInfo, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	if err := root.Close(); err != nil {
		return nil, err
	}
	return info, nil
}

// gitExcludeRepository owns the Git metadata handles of one exclude update:
// the common directory that was identity-checked against the project's .git
// entry and, once opened, its info directory. The exclude file is appended
// to, verified and rolled back only through these retained handles; after
// the identity check, neither directory is opened by name again.
type gitExcludeRepository struct {
	marker         gitMarker
	common         *os.Root
	commonIdentity os.FileInfo
	info           *os.Root
	infoIdentity   os.FileInfo
	createdInfo    bool
}

// bindGitExcludeRepository compares the Git records with the marker. The
// layout is verified only when the marker is a real directory and both the
// Git directory and the common directory that Git reported are that same
// directory, compared by identity and never by name. A mismatch is not an
// error: the layout is unverified and the caller decides what init does.
func bindGitExcludeRepository(marker *gitMarker, gitDirectory, commonDirectory string) (repository *gitExcludeRepository, verified bool, err error) {
	if marker == nil || !isPlainDirectory(marker.identity) {
		return nil, false, nil
	}
	gitIdentity, err := openDirectoryIdentity(gitDirectory)
	if err != nil {
		return nil, false, fmt.Errorf("open Git directory: %w", err)
	}
	if !os.SameFile(gitIdentity, marker.identity) {
		return nil, false, nil
	}
	common, err := os.OpenRoot(commonDirectory)
	if err != nil {
		return nil, false, fmt.Errorf("open Git common directory: %w", err)
	}
	commonIdentity, err := common.Stat(".")
	if err != nil {
		return nil, false, errors.Join(fmt.Errorf("inspect Git common directory: %w", err), common.Close())
	}
	if !os.SameFile(commonIdentity, marker.identity) {
		if err := common.Close(); err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	if !marker.confirmed(commonIdentity) {
		return nil, false, errors.Join(errGitExcludeBindingChanged, common.Close())
	}
	if err := checkHeldDirectory(common, trustProject); err != nil {
		return nil, false, errors.Join(fmt.Errorf("verify Git common directory protection: %w", err), common.Close())
	}
	return &gitExcludeRepository{marker: *marker, common: common, commonIdentity: commonIdentity}, true, nil
}

// close releases the info handle before the common handle.
func (repository *gitExcludeRepository) close() error {
	var result error
	if repository.info != nil {
		result = repository.info.Close()
		repository.info = nil
	}
	if repository.common != nil {
		err := repository.common.Close()
		repository.common = nil
		result = errors.Join(result, err)
	}
	return result
}

// openInfo opens the info directory of the common directory through the
// retained common handle. A missing directory is created only when create is
// set, and a successful creation is recorded at once so that a rollback can
// remove it through the same handle.
func (repository *gitExcludeRepository) openInfo(create bool) error {
	info, err := repository.common.Lstat("info")
	if errors.Is(err, os.ErrNotExist) && create {
		if err := repository.common.Mkdir("info", 0700); err != nil {
			return fmt.Errorf("create exclude directory: %w", err)
		}
		repository.createdInfo = true
		info, err = repository.common.Lstat("info")
	}
	if err != nil {
		return fmt.Errorf("inspect exclude directory: %w", err)
	}
	if !isPlainDirectory(info) {
		return fmt.Errorf("exclude parent is not a safe directory")
	}
	repository.infoIdentity = info
	opened, err := repository.common.OpenRoot("info")
	if err != nil {
		return fmt.Errorf("open exclude directory: %w", err)
	}
	repository.info = opened
	current, err := opened.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		closeErr := opened.Close()
		repository.info = nil
		return errors.Join(fmt.Errorf("exclude directory changed while opening"), closeErr)
	}
	repository.infoIdentity = current
	if err := checkHeldDirectory(opened, trustProject); err != nil {
		return fmt.Errorf("verify exclude directory protection: %w", err)
	}
	return nil
}

// confirmInfoBinding checks through the retained common handle that the
// name info still leads to the info directory of this repository.
func (repository *gitExcludeRepository) confirmInfoBinding() error {
	current, err := repository.common.Lstat("info")
	if err != nil {
		return fmt.Errorf("inspect exclude directory: %w", err)
	}
	if !isPlainDirectory(current) {
		return fmt.Errorf("exclude parent is not a safe directory")
	}
	if repository.infoIdentity != nil && !os.SameFile(repository.infoIdentity, current) {
		return fmt.Errorf("exclude directory identity changed after update")
	}
	return nil
}

// gitExcludeChange describes one append to the exclude file. It refers to
// the repository that owns the handles; a rollback reaches the exclude file
// only through them.
type gitExcludeChange struct {
	repository   *gitExcludeRepository
	identity     os.FileInfo
	originalSize int64
	appended     []byte
	created      bool
}

// appendRule appends the ignore rule to the exclude file inside the info
// directory of the repository, creating the file when it is missing.
func (repository *gitExcludeRepository) appendRule() (change gitExcludeChange, returnErr error) {
	change = gitExcludeChange{repository: repository}
	if err := repository.openInfo(true); err != nil {
		return change, err
	}
	root := repository.info
	const name = "exclude"

	info, err := root.Lstat(name)
	created := errors.Is(err, os.ErrNotExist)
	flags := os.O_RDWR | os.O_APPEND
	if created {
		flags |= os.O_CREATE | os.O_EXCL
	} else if err != nil {
		return change, fmt.Errorf("inspect exclude file: %w", err)
	} else if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return change, fmt.Errorf("exclude path is not a safe regular file")
	}
	file, err := root.OpenFile(name, flags, 0600)
	if err != nil {
		return change, fmt.Errorf("open exclude file: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return change, fmt.Errorf("inspect opened exclude file: %w", err)
	}
	current, err := root.Lstat(name)
	if err != nil || !opened.Mode().IsRegular() || !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return change, fmt.Errorf("exclude file changed while opening")
	}
	// A file with more than one name is refused before anything is recorded,
	// so that nothing was appended and a rollback has nothing to undo.
	if excludeFileHasMultipleLinks(file, opened) {
		return change, fmt.Errorf("exclude file has more than one link")
	}
	if created {
		// Record the file we exclusively created, so even a refusal of
		// its inherited protection can remove our own empty file.
		change.identity = opened
		change.created = true
	}
	if err := verifyStateTrust(file); err != nil {
		return change, fmt.Errorf("verify exclude file protection: %w", err)
	}
	change.identity = opened

	size := opened.Size()
	change.originalSize = size
	tailSize := min(size, int64(len(gitExcludeRule)+3))
	if tailSize > 0 {
		tail := make([]byte, tailSize)
		read, readErr := file.ReadAt(tail, size-tailSize)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return change, fmt.Errorf("inspect exclude contents: %w", readErr)
		}
		tail = bytes.TrimSuffix(tail[:read], []byte("\n"))
		tail = bytes.TrimSuffix(tail, []byte("\r"))
		if separator := bytes.LastIndexByte(tail, '\n'); separator >= 0 {
			tail = tail[separator+1:]
		}
		if bytes.Equal(tail, []byte(gitExcludeRule)) {
			return change, nil
		}
	}
	addition := make([]byte, 0, len(gitExcludeRule)+2)
	if size > 0 {
		last := []byte{0}
		if _, err := file.ReadAt(last, size-1); err != nil {
			return change, fmt.Errorf("inspect exclude terminator: %w", err)
		}
		if last[0] != '\n' {
			addition = append(addition, '\n')
		}
	}
	addition = append(addition, gitExcludeRule...)
	addition = append(addition, '\n')
	written, err := file.Write(addition)
	if written > 0 && written <= len(addition) {
		change.appended = append([]byte(nil), addition[:written]...)
	}
	if err != nil {
		return change, fmt.Errorf("write exclude rule: %w", err)
	}
	if written != len(addition) {
		return change, fmt.Errorf("write exclude rule: %w", io.ErrShortWrite)
	}
	if err := file.Sync(); err != nil {
		return change, fmt.Errorf("sync exclude file: %w", err)
	}
	current, err = root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return change, fmt.Errorf("exclude file changed while writing")
	}
	return change, nil
}
