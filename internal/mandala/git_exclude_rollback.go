package mandala

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// errGitExcludeBindingChanged reports that the retained handles no longer
// belong to the .git entry of the project.
var errGitExcludeBindingChanged = errors.New("Git metadata directory is no longer the repository that contains this project")

// rollback undoes change through the handles retained by its repository;
// neither directory is opened by name again. The exclude file is restored
// only while it is still the file that was appended to, still reachable
// under its name in the retained info directory, and still holding exactly
// the appended bytes.
func (change gitExcludeChange) rollback() (returnErr error) {
	repository := change.repository
	if repository == nil || repository.common == nil {
		return nil
	}
	// Nothing was appended and no directory was created: nothing to undo.
	if change.identity == nil && !repository.createdInfo {
		return nil
	}
	err := repository.confirmInfoBinding()
	if err != nil {
		if repository.createdInfo && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open exclude directory for rollback: %w", err)
	}
	// A change that has not opened the info directory yet (nothing was
	// appended) reaches it through the retained common handle.
	if repository.info == nil {
		if err := repository.openInfo(false); err != nil {
			return fmt.Errorf("open exclude directory for rollback: %w", err)
		}
	}
	if change.identity == nil {
		return repository.removeCreatedInfo()
	}
	if err := checkHeldDirectory(repository.info, trustProject); err != nil {
		return fmt.Errorf("verify exclude directory protection for rollback: %w", err)
	}
	root := repository.info
	const name = "exclude"

	current, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return repository.removeCreatedInfo()
	}
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(change.identity, current) {
		return fmt.Errorf("exclude file identity changed after update")
	}
	file, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open exclude file for rollback: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, file.Close())
		}
	}()
	opened, err := file.Stat()
	expectedSize := change.originalSize + int64(len(change.appended))
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(change.identity, opened) || opened.Size() != expectedSize {
		return fmt.Errorf("exclude file content changed after update")
	}
	if !change.created || expectedSize != 0 {
		if err := verifyStateTrust(file); err != nil {
			return fmt.Errorf("verify exclude file protection for rollback: %w", err)
		}
	} else if excludeFileHasMultipleLinks(file, opened) {
		return fmt.Errorf("created exclude file has more than one link")
	}
	appended := make([]byte, len(change.appended))
	read, err := file.ReadAt(appended, change.originalSize)
	if err != nil || read != len(appended) || !bytes.Equal(appended, change.appended) {
		return fmt.Errorf("exclude file content changed after update")
	}
	current, err = root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(change.identity, current) {
		return fmt.Errorf("exclude file identity changed before rollback")
	}
	if change.created {
		if err := file.Close(); err != nil {
			return fmt.Errorf("close created exclude before rollback: %w", err)
		}
		closed = true
		current, err = root.Lstat(name)
		if err != nil || !current.Mode().IsRegular() || !os.SameFile(change.identity, current) {
			return fmt.Errorf("created exclude file changed before rollback")
		}
		if err := root.Remove(name); err != nil {
			return fmt.Errorf("remove created exclude during rollback: %w", err)
		}
		return repository.removeCreatedInfo()
	}
	if err := file.Truncate(change.originalSize); err != nil {
		return fmt.Errorf("truncate exclude during rollback: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync exclude rollback: %w", err)
	}
	return nil
}

// removeCreatedInfo removes an info directory that this repository created,
// through the retained common handle and only while it is empty. The info
// handle is closed first so that it cannot keep the directory in use.
func (repository *gitExcludeRepository) removeCreatedInfo() error {
	if !repository.createdInfo {
		return nil
	}
	err := repository.confirmInfoBinding()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open created exclude directory for rollback: %w", err)
	}
	if repository.info != nil {
		if err := repository.requireEmptyInfo(); err != nil {
			return err
		}
		if err := repository.info.Close(); err != nil {
			repository.info = nil
			return fmt.Errorf("close exclude directory before rollback: %w", err)
		}
		repository.info = nil
	}
	if err := repository.common.Remove("info"); err != nil {
		return fmt.Errorf("remove created exclude directory during rollback: %w", err)
	}
	return nil
}

// requireEmptyInfo fails when the retained info directory holds an entry.
func (repository *gitExcludeRepository) requireEmptyInfo() error {
	opened, err := repository.info.Open(".")
	if err != nil {
		return fmt.Errorf("inspect created exclude directory: %w", err)
	}
	entries, readErr := opened.ReadDir(1)
	closeErr := opened.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return errors.Join(fmt.Errorf("inspect created exclude directory: %w", readErr), closeErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if len(entries) != 0 {
		return fmt.Errorf("created exclude directory contains concurrent data")
	}
	return nil
}

// validateBinding confirms through the retained handles that the marker is
// still the verified Git metadata directory, that its info directory is
// still the one that was opened, and that the exclude file is still the
// file that was appended to. It runs after the last Git probe, so that a
// binding lost while Git ran is observed before init succeeds.
func (change gitExcludeChange) validateBinding() error {
	repository := change.repository
	if repository == nil {
		return nil
	}
	if !repository.marker.confirmed(repository.commonIdentity) {
		return errGitExcludeBindingChanged
	}
	if err := repository.confirmInfoBinding(); err != nil {
		return errGitExcludeBindingChanged
	}
	if change.identity != nil {
		exclude, err := repository.info.Lstat("exclude")
		if err != nil || !exclude.Mode().IsRegular() || !os.SameFile(exclude, change.identity) {
			return errGitExcludeBindingChanged
		}
	}
	return nil
}
