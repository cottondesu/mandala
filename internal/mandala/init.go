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
// is. The root is a named path: see initProjectNoticingAt.
func initProjectNoticing(root string, state State, hooks initHooks, notice *gitExcludeNotice) error {
	return initProjectNoticingAt(root, false, state, hooks, notice)
}

// initProjectNoticingAt is initProjectNoticing for a root that may be the
// working directory of the process (bindCWD). Only the first acquisition of
// the project directory differs: before anything below it is inspected, the
// directory the process works in must be the validated one. A disagreement
// is refused here, before the ancestor walk, the Git phase and any state.
func initProjectNoticingAt(root string, bindCWD bool, state State, hooks initHooks, notice *gitExcludeNotice) error {
	return initialProjectPath{path: root, bindCWD: bindCWD}.initProjectNoticing(state, hooks, notice)
}

func (path initialProjectPath) initProjectNoticing(state State, hooks initHooks, notice *gitExcludeNotice) error {
	if err := state.Validate(); err != nil {
		return err
	}
	p, err := path.selectCandidate()
	if err != nil {
		return selectionFailure(err)
	}
	defer p.Close()

	// Before anything below the project directory is inspected, and before
	// the Git phase, the project directory and every ancestor of it must be
	// verifiably protected: a target whose protection cannot be proven is
	// refused, and nothing is changed for it.
	if err := p.verifyProjectTrust(); err != nil {
		return selectionFailure(err)
	}
	opened, err := p.proj.Stat(".")
	if err != nil {
		return fmt.Errorf("inspect project directory: %w", err)
	}
	if err := checkInitAncestors(p); err != nil {
		return err
	}
	missing, err := validateInitTarget(p)
	if err != nil {
		return err
	}
	if missing {
		if err := verifyBoundaryCreation(p.proj); err != nil {
			return err
		}
	}
	// The Git phase is bound to the selected project: it inspects the project
	// through this handle and changes Git metadata only when that metadata is
	// verified against it. The project pathname is confirmed again below,
	// before any change is made through the state root.
	phase, err := ensureGitLocalExclude(p)
	if err != nil {
		return err
	}
	published, err := os.OpenRoot(p.root)
	if err != nil {
		return initProjectChanged()
	}
	reached, err := published.Stat(".")
	published.Close()
	if err != nil || !os.SameFile(opened, reached) {
		return initProjectChanged()
	}

	// created is the handle the boundary was created by, when the platform
	// creates it natively (Windows); it stays open until the state root
	// acquired below is proven to be that directory.
	var created *os.File
	if missing {
		handle, err := createBoundary(p.proj)
		switch {
		case err == nil:
			created = handle
			if hooks.afterMkdir != nil {
				if err := hooks.afterMkdir(p.proj); err != nil {
					created.Close()
					return err
				}
			}
		case errors.Is(err, os.ErrExist):
			// Another init created the boundary while this one was in its Git
			// phase. That boundary is not this command's: nothing is attached
			// to it and nothing is published into it.
			return problem("E_STATE_INVALID", "project state directory appeared during initialization")
		default:
			return fmt.Errorf("create project directory: %w", err)
		}
	}
	// An existing boundary keeps the state root that was acquired for it
	// above. For a boundary this command created, the first rooted open after
	// the creation establishes the identity of the state directory, which is
	// then compared with the directory the creation made; its protection is
	// verified through the root before anything is published into it.
	if p.dir == nil {
		if err := p.acquireStateDirectory(); err != nil {
			created.Close()
			return err
		}
		if created != nil {
			if err := confirmCreatedBoundary(p, created); err != nil {
				created.Close()
				return err
			}
			created.Close()
		}
	}
	if err := writeState(p.dir, state, &hooks); err != nil {
		return err
	}
	*notice = phase
	return nil
}

// Verify inherited policy before creating the boundary or changing Git metadata.
var verifyBoundaryCreation = func(*os.Root) error { return nil }

// createBoundary creates the state directory .mandala exclusively under the
// held project directory, refusing to create it when the name is taken. It
// returns the handle the directory was created by when the platform creates
// it natively, else nil. Windows replaces it with a native creation that
// names the owner and the protected access list of the new directory.
var createBoundary = func(proj *os.Root) (*os.File, error) {
	if err := proj.Mkdir(".mandala", 0700); err != nil {
		return nil, err
	}
	return nil, nil
}

// confirmCreatedBoundary proves that the state root acquired for a boundary
// this command created is the directory the creation handle refers to.
func confirmCreatedBoundary(p *project, created *os.File) error {
	made, err := created.Stat()
	if err != nil {
		return fmt.Errorf("inspect created project directory: %w", err)
	}
	acquired, err := p.dir.Stat(".")
	if err != nil || !os.SameFile(made, acquired) {
		return initProjectChanged()
	}
	return nil
}

// checkInitAncestors walks from the selected project to the file system root
// and refuses when any ancestor holds a .mandala entry. Each ancestor is
// held as a root while it is inspected, and must still contain, under the
// name it was reached through, the directory that was held one level below.
// Their protection was verified by verifyProjectTrust before this walk.
func checkInitAncestors(p *project) error {
	level := &searchLevel{path: p.root, root: p.proj, borrowed: true}
	defer func() { level.release() }()
	for filepath.Dir(level.path) != level.path {
		next, err := level.parent("inspect ancestor project", "inspect ancestor project")
		if err != nil {
			if errors.Is(err, errSelectionChanged) {
				return initProjectChanged()
			}
			return err
		}
		level.release()
		level = next
		if _, err := level.entry(".mandala"); err == nil {
			return problem("E_STATE_INVALID", "cannot initialize below an existing .mandala boundary")
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect ancestor project: %w", err)
		}
	}
	return nil
}

func initProjectChanged() error {
	return problem("E_STATE_INVALID", "project directory changed while opening")
}

// validateInitTarget reports whether the selected project has no state
// directory yet, in which case init creates it. An existing state directory
// is acquired through the project root and kept for the publication; init
// refuses when it already holds a state.json.
func validateInitTarget(p *project) (missing bool, err error) {
	entry, err := p.stateBoundary()
	if err != nil {
		if isProblem(err, "E_NO_PROJECT") {
			return true, nil
		}
		return false, err
	}
	if err := p.openStateDirectory(entry); err != nil {
		return false, err
	}
	if _, err := p.dir.Lstat("state.json"); err == nil {
		return false, initStateExists(filepath.Join(p.root, ".mandala"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect state before init: %w", err)
	}
	return false, nil
}

func initStateExists(dir string) error {
	return problem("E_STATE_INVALID", "state.json already exists in %q", dir)
}
