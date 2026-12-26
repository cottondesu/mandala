package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type initHooks struct {
	afterMkdir    func(proj *os.Root) error
	beforePublish func(dir *os.Root) error
	link          func(dir *os.Root, oldName, newName string) error
	rename        func(dir *os.Root, name string, temporary os.FileInfo) error
	remove        func(dir *os.Root, name string) error
}

func Init(root string, state State) error {
	return initProject(root, state, initHooks{})
}

func initProject(root string, state State, hooks initHooks) error {
	var notice gitExcludeNotice
	return initProjectNoticing(root, state, hooks, &notice)
}

// initProjectNoticing is initProject with the notice of the Git phase
// handed to the command layer. The notice is published only after the state
// is.
func initProjectNoticing(root string, state State, hooks initHooks, notice *gitExcludeNotice) error {
	if err := state.Validate(); err != nil {
		return err
	}
	root, err := canonicalDirectory(root)
	if err != nil {
		return err
	}
	proj, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open project directory: %w", err)
	}
	defer proj.Close()

	opened, err := proj.Stat(".")
	if err != nil {
		return fmt.Errorf("inspect project directory: %w", err)
	}
	if err := checkInitAncestors(root, opened); err != nil {
		return err
	}
	missing, err := validateInitTarget(proj, root)
	if err != nil {
		return err
	}
	// The Git phase is bound to proj: it inspects the project through this
	// handle and changes Git metadata only when that metadata is verified
	// against it. The project pathname is confirmed again below, before any
	// change is made through the state root.
	phase, err := ensureGitLocalExclude(proj, root)
	if err != nil {
		return err
	}
	published, err := os.OpenRoot(root)
	if err != nil {
		return initProjectChanged()
	}
	reached, err := published.Stat(".")
	published.Close()
	if err != nil || !os.SameFile(opened, reached) {
		return initProjectChanged()
	}

	if missing {
		err := proj.Mkdir(".mandala", 0700)
		switch {
		case err == nil:
			if hooks.afterMkdir != nil {
				if err := hooks.afterMkdir(proj); err != nil {
					return err
				}
			}
		case !errors.Is(err, os.ErrExist):
			return fmt.Errorf("create project directory: %w", err)
		}
	}
	dir, err := openStateDirectory(proj, root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := writeState(dir, state, &hooks); err != nil {
		return err
	}
	*notice = phase
	return nil
}

// checkInitAncestors walks from the project to the file system root. Every
// ancestor is inspected by pathname, which needs search permission only and
// never read permission on an ancestor: each must still hold, under the name
// it was reached through, the directory that was reached one level below,
// and none may hold a .mandala entry.
func checkInitAncestors(root string, child os.FileInfo) error {
	for path := root; filepath.Dir(path) != path; {
		parent := filepath.Dir(path)
		entry, entryErr := os.Lstat(path)
		if entryErr != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 || !os.SameFile(entry, child) {
			return initProjectChanged()
		}
		_, boundaryErr := os.Lstat(filepath.Join(parent, ".mandala"))
		if boundaryErr == nil {
			return problem("E_STATE_INVALID", "cannot initialize below an existing .mandala boundary")
		}
		if !errors.Is(boundaryErr, os.ErrNotExist) {
			return fmt.Errorf("inspect ancestor project: %w", boundaryErr)
		}
		identity, err := os.Lstat(parent)
		if err != nil {
			return fmt.Errorf("inspect ancestor project: %w", err)
		}
		child, path = identity, parent
	}
	return nil
}

func initProjectChanged() error {
	return problem("E_STATE_INVALID", "project directory changed while opening")
}

func validateInitTarget(proj *os.Root, root string) (missing bool, err error) {
	info, err := proj.Lstat(".mandala")
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect project directory: %w", err)
	}
	dir := filepath.Join(root, ".mandala")
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, problem("E_STATE_INVALID", "%q is not a regular directory", dir)
	}
	if _, err := proj.Lstat(".mandala/state.json"); err == nil {
		return false, initStateExists(dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect state before init: %w", err)
	}
	return false, nil
}

func initStateExists(dir string) error {
	return problem("E_STATE_INVALID", "state.json already exists in %q", dir)
}
