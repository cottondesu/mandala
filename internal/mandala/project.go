package mandala

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// projectStart is the directory a command is started in, as its entry point
// names it. processCWD reports that path is the working directory of the
// process itself, as it is when the command line is run, and not a directory
// that a caller supplied by name. Only then is the identity of the start
// directory bound before its first observation; see validatedProjectIdentity.
type projectStart struct {
	path       string
	processCWD bool
}

// selectProject selects the project for a start directory supplied by name,
// which never is bound to the working directory of the process.
func selectProject(start, override string) (*project, error) {
	return selectProjectAt(projectStart{path: start}, override)
}

// selectProjectAt selects the project a command operates on and returns it
// with both of its handles held: the project directory, verified against an
// eager observation of its path, and the state directory inside it, verified
// against the rooted observation of its .mandala entry. An explicit override
// is the exact project; otherwise the nearest project is found from the start
// directory upward, and a start directory that is the working directory of
// the process is bound to that first. The caller is the single owner of the
// result and releases it with Close. On error nothing is retained.
func selectProjectAt(start projectStart, override string) (*project, error) {
	if override == "" {
		p, err := selectDiscoveredProject(start.path, start.processCWD)
		return p, selectionFailure(err)
	}
	p, err := start.exactPath(override).selectExact()
	if isProblem(err, "E_NO_PROJECT") {
		return nil, problem("E_NO_PROJECT", "no .mandala project found")
	}
	return p, err
}

// projectPath is the exact path an override names. A relative override is
// resolved against the invocation directory start.
func projectPath(start, override string) string {
	path := override
	if start != "" && !filepath.IsAbs(path) {
		path = start + string(filepath.Separator) + path
	}
	return path
}

type initialProjectPath struct {
	path     string
	bindCWD  bool
	relative string
}

func (start projectStart) exactPath(override string) initialProjectPath {
	switch {
	case override == "":
		return initialProjectPath{path: start.path, bindCWD: start.processCWD}
	case start.processCWD && !filepath.IsAbs(override):
		return initialProjectPath{path: start.path, bindCWD: true, relative: override}
	default:
		return initialProjectPath{path: projectPath(start.path, override)}
	}
}

// selectExactProject selects the project at the exact path, state directory
// included, for the paths that name their target: an override, and clean.
// The project directory and its ancestors must be verifiably protected before
// the state directory is acquired.
func selectExactProject(path string) (*project, error) {
	return initialProjectPath{path: path}.selectExact()
}

func (path initialProjectPath) selectExact() (*project, error) {
	p, err := path.selectCandidate()
	if err != nil {
		return nil, selectionFailure(err)
	}
	if err := p.verifyProjectTrust(); err != nil {
		p.Close()
		return nil, selectionFailure(err)
	}
	if err := p.acquireStateDirectory(); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// selectCandidateProject acquires the exact directory that path names as a
// project root, without its state directory, for a path that never is bound
// to the working directory of the process.
func selectCandidateProject(path string) (*project, error) {
	return initialProjectPath{path: path}.selectCandidate()
}

// selectCandidate acquires the exact directory that path names as a
// project root, without its state directory: the command with an exact
// target decides what a .mandala entry means. The path is validated and
// resolved first; the result of that is a path and the identity of the
// directory found there. The directory is then observed eagerly, compared
// with that identity when one was established for the path, opened through
// the selection seam, and the root is returned only when it has the observed
// identity.
//
// A directory that cannot be opened as a root cannot be held, so its
// protection cannot be verified; it is refused with E_STATE_INVALID rather
// than decided by observation of its path.
func (path initialProjectPath) selectCandidate() (*project, error) {
	root, proj, err := path.open()
	if err != nil {
		return nil, selectionFailure(err)
	}
	return &project{root: root, proj: proj}, nil
}

// selectDiscoveredProject finds the nearest project at start or above it and
// selects it, state directory included. Every directory of the way is held
// while it is inspected and released when its checked parent takes over, so
// the walk holds a bounded number of handles however deep the start is. The
// search advances only past an ordinary absence: an invalid .mandala entry,
// a directory that changed under the walk, or a boundary whose state
// directory cannot be acquired ends the search, and no farther project is
// used instead. When bindCWD reports that start is the working directory of
// the process, the first directory is bound to that before it is observed.
func selectDiscoveredProject(start string, bindCWD bool) (*project, error) {
	level, err := holdSearchLevel(start, bindCWD)
	if err != nil {
		return nil, err
	}
	defer func() { level.release() }()
	for {
		entry, err := level.entry(".mandala")
		switch {
		case err == nil:
			if !isPlainDirectory(entry) {
				return nil, problem("E_STATE_INVALID", "%q is not a regular directory", filepath.Join(level.path, ".mandala"))
			}
			p, err := level.selectProject(entry)
			if err != nil {
				return nil, selectionFailure(err)
			}
			return p, nil
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("inspect project directory: %w", err)
		}
		if err := verifyHeldDirectory(level.root, trustAncestor); err != nil {
			return nil, err
		}
		if filepath.Dir(level.path) == level.path {
			return nil, problem("E_NO_PROJECT", "no .mandala project found")
		}
		next, err := level.parent("open project directory", "inspect project directory")
		if err != nil {
			return nil, selectionFailure(err)
		}
		level.release()
		level = next
	}
}

func canonicalDirectory(path string) (string, error) {
	root, _, err := resolveProjectDirectory(path)
	return root, err
}

// resolveProjectDirectory validates path and resolves it to the canonical
// spelling of the directory it names, following links everywhere in the path
// as the selection follows them, and returns the identity of the directory
// found there as the type check observed it. The result is a path and an
// observation only: it does not establish that a later use of the path
// reaches the same directory.
func resolveProjectDirectory(path string) (string, os.FileInfo, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve project path: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, fmt.Errorf("resolve project path: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", nil, fmt.Errorf("inspect project path: %w", err)
	}
	if !info.IsDir() {
		return "", nil, problem("E_USAGE", "project path %q is not a directory", path)
	}
	return root, info, nil
}

// openInitialDirectory acquires the first directory a selection starts from:
// the path is resolved, the identity established for it by
// validatedProjectIdentity is expected of the eager observation, and the
// directory is opened as openObservedDirectory describes. The canonical
// spelling of the path is returned with the root, so that the caller holds
// the name of the directory that was resolved, not the name it was given.
// A directory that cannot be opened is refused: it cannot be held, so its
// protection cannot be verified.
func openInitialDirectory(path string, bindCWD bool) (string, *os.Root, error) {
	return initialProjectPath{path: path, bindCWD: bindCWD}.open()
}

func (start initialProjectPath) open() (string, *os.Root, error) {
	path := start.path
	var expected os.FileInfo
	if start.bindCWD {
		// Bind the process working directory before the protected walk,
		// then compare its identity with the directory reached by that walk.
		_, named, err := resolveProjectDirectory(path)
		if err != nil {
			return "", nil, err
		}
		expected, err = validatedProjectIdentity(named, true)
		if err != nil {
			return "", nil, selectionFailure(err)
		}
	}
	root, observed, err := observeProtectedProjectPath(path, expected, start.relative)
	if err != nil {
		return "", nil, err
	}
	proj, err := openObservedDirectory(root, "open project directory", "inspect project directory", observed)
	return root, proj, err
}

// Clean removes the state of the project that start, or the exact override,
// names. A project without a .mandala entry is nothing to clean and a
// success. Everything else goes through the selected project.
func Clean(start, override string) error {
	return cleanAtPath(start, false, override)
}

// cleanAtPath is Clean for a start directory that optionally is the working
// directory of the process; an override always is a path supplied by name.
func cleanAtPath(start string, bindCWD bool, override string) error {
	p, err := (projectStart{path: start, processCWD: bindCWD}).exactPath(override).selectExact()
	if isProblem(err, "E_NO_PROJECT") {
		return nil
	}
	if err != nil {
		return err
	}
	defer p.Close()
	return p.clean()
}

// clean removes state.json, and nothing else, only through the handles the
// project opened. Before state.json is removed, it is verified the way every
// state is verified when read: a regular file with a single link, owned by the
// effective user, that no other principal can write, holding a valid state.
// A state that fails that verification, or a .mandala entry that no longer is
// the directory read, removes nothing. The .mandala directory itself stays as
// the project's boundary: an empty boundary makes the directory still a
// project, below which no other project is initialized, and a later init in the same
// place reuses it. Nothing outside the held state directory
// is touched.
func (p *project) clean() error {
	_, err := p.dir.Lstat("state.json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect state: %w", err)
	}
	if _, err := loadFromDirectory(p.dir); err != nil {
		return err
	}
	if err := p.confirmStateDirectory(); err != nil {
		return err
	}
	if err := p.dir.Remove("state.json"); err != nil {
		return fmt.Errorf("remove state: %w", err)
	}
	if afterStateRemoval != nil {
		afterStateRemoval(p)
	}
	// The removal above acted through the held state directory. When the
	// boundary entry changed since, the command refuses, but what was
	// removed was removed from the state directory that was read.
	return p.confirmStateDirectory()
}

// afterStateRemoval is called by clean once state.json has been removed
// through the held state directory and before the boundary is confirmed one
// last time. Tests replace it to act in that interval.
var afterStateRemoval func(p *project)

// confirmStateDirectory checks that the .mandala entry of the held project
// directory still is the state directory held by p. This is an observation
// at one moment, not a lock: an entry that cannot be observed is a change.
func (p *project) confirmStateDirectory() error {
	current, err := p.proj.Lstat(".mandala")
	opened, statErr := p.dir.Stat(".")
	if err != nil || statErr != nil || !os.SameFile(current, opened) {
		return problem("E_STATE_INVALID", "project directory changed during cleanup")
	}
	return nil
}

// isProblem reports whether err is the problem with the given code.
func isProblem(err error, code string) bool {
	var p *Problem
	return errors.As(err, &p) && p.Code == code
}

// errSelectionChanged reports that a directory no longer is the directory
// that was observed or held a moment earlier.
var errSelectionChanged = errors.New("project directory changed while opening")

// selectionFailure classifies a selection error for the command layer: a
// directory that changed under the selection is a detectably changed
// boundary, E_STATE_INVALID. Every other error is returned unchanged.
func selectionFailure(err error) error {
	if errors.Is(err, errSelectionChanged) {
		return problem("E_STATE_INVALID", "project directory changed while opening")
	}
	return err
}

// directoryObservation is one eager observation of the identity of the
// directory at a path. The identity is read at observation time, so that a
// later os.SameFile comparison describes the directory that was there and
// not whatever occupies the path when the comparison is made. On Windows the
// identity is read through a metadata handle that stays open until close.
type directoryObservation struct {
	info     os.FileInfo
	handle   *os.File
	released bool
}

// close releases what the observation holds. It is idempotent.
func (o *directoryObservation) close() {
	if o == nil || o.released {
		return
	}
	o.released = true
	if o.handle != nil {
		_ = o.handle.Close()
	}
}

// observeDirectory observes the directory at path eagerly. A link at the
// final element is followed, as the directories are followed everywhere in a
// path: the project directory, its ancestors and the directories named in
// them are components of the path to the project, not its boundary. On
// Windows project_identity_windows.go replaces it once during package
// initialization with a handle-derived observation, because Windows reads a
// file ID lazily.
var observeDirectory = func(path string) (*directoryObservation, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return &directoryObservation{info: info}, nil
}

// observeEntry observes the entry at path eagerly and without following a
// link at the final element, as os.Lstat does. It is the observation of the
// entries that decide what a directory is: the .mandala entry, which must be
// a plain directory to be a project boundary, and the .git entry. Links in
// the path components are followed as before. On Windows
// project_identity_windows.go replaces it once during package initialization
// with a handle-derived observation, because Windows reads a file ID lazily.
var observeEntry = func(path string) (*directoryObservation, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return &directoryObservation{info: info}, nil
}

// openSelectionRoot is the single acquisition of an operational root during
// project selection: the directory named by path when parent is nil, or the
// named entry of an owned parent. It is called after the eager observation of
// the directory and immediately before the open; the caller compares the
// identity the root reports with the observation before the root is used.
// Tests replace it to act in that interval.
var openSelectionRoot = func(parent *os.Root, name string) (*os.Root, error) {
	if parent == nil {
		return os.OpenRoot(name)
	}
	return parent.OpenRoot(name)
}

// openObservedDirectory observes path eagerly and opens it as an operational
// root through the selection seam. When expected is not nil it is an
// identity established for the directory before this observation, and the
// observation must have it: a directory that is not the expected one is a
// change, refused before anything is opened. The root is returned only when
// it has the observed identity. A directory that cannot be opened for a
// permission reason cannot be held, so its protection cannot be verified;
// it is refused with E_STATE_INVALID, both as a target and as an ancestor on
// the way up. Any other failure is reported under openStage when the open
// failed and under inspectStage when an observation did; an empty stage
// leaves the error as it is.
func openObservedDirectory(path, openStage, inspectStage string, expected os.FileInfo) (*os.Root, error) {
	observation, err := observeDirectory(path)
	if err != nil {
		return nil, stageFailure(inspectStage, err)
	}
	defer observation.close()
	if !isPlainDirectory(observation.info) {
		return nil, errSelectionChanged
	}
	if expected != nil && !os.SameFile(observation.info, expected) {
		return nil, errSelectionChanged
	}
	root, openErr := openSelectionRoot(nil, path)
	if openErr != nil {
		if errors.Is(openErr, fs.ErrPermission) {
			return nil, problem("E_STATE_INVALID", "%s cannot be held for verification: %v", path, openErr)
		}
		return nil, stageFailure(openStage, openErr)
	}
	opened, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, stageFailure(inspectStage, err)
	}
	if !os.SameFile(opened, observation.info) {
		root.Close()
		return nil, errSelectionChanged
	}
	return root, nil
}

func stageFailure(stage string, err error) error {
	if stage == "" {
		return err
	}
	return fmt.Errorf("%s: %w", stage, err)
}

// searchLevel is one directory on the way from a project up to the file
// system root, held as an os.Root owned by the level or borrowed from the
// caller. A directory that cannot be opened is not held at all: the walk
// refuses instead of relying on observations of its path.
type searchLevel struct {
	path     string
	root     *os.Root
	borrowed bool // root belongs to the caller and is not released
}

// holdSearchLevel takes hold of the directory at path for a search. The
// level holds the canonical spelling of the path under which the directory
// was acquired.
func holdSearchLevel(path string, bindCWD bool) (*searchLevel, error) {
	canonical, root, err := openInitialDirectory(path, bindCWD)
	if err != nil {
		return nil, selectionFailure(err)
	}
	return &searchLevel{path: canonical, root: root}, nil
}

// identity returns the identity of the held directory as it is held.
func (l *searchLevel) identity() (os.FileInfo, error) {
	if l.root == nil {
		return nil, errSelectionChanged
	}
	return l.root.Stat(".")
}

// entry observes the named entry of the held directory without following a
// link at that entry.
func (l *searchLevel) entry(name string) (os.FileInfo, error) {
	if l.root == nil {
		return nil, errSelectionChanged
	}
	return l.root.Lstat(name)
}

// parent takes hold of the parent of the held directory and proves on the
// way that the parent still contains, under the name the child was reached
// through, the directory the child stands for. The parent is held as a root
// and the proof is its own entry for the child: a plain entry must be the
// directory the child was opened as, and a link is followed by its path, as
// the path to the child goes through it, and must lead to that directory. A
// rooted stat cannot make that proof for a link that leads out of the parent,
// which os.Root refuses to follow. A parent that cannot be opened is
// refused; errors are staged as in openObservedDirectory.
func (l *searchLevel) parent(openStage, inspectStage string) (*searchLevel, error) {
	parentPath, base := filepath.Dir(l.path), filepath.Base(l.path)
	child, err := l.identity()
	if err != nil {
		return nil, stageFailure(inspectStage, err)
	}
	root, err := openObservedDirectory(parentPath, openStage, inspectStage, nil)
	if err != nil {
		return nil, err
	}
	entry, err := root.Lstat(base)
	if err != nil {
		root.Close()
		return nil, stageFailure(inspectStage, err)
	}
	if !isPlainDirectory(entry) {
		// The entry is a link. It is followed by its path, and it must
		// lead to the directory the child was opened as.
		linked, err := observeDirectory(l.path)
		if err != nil {
			root.Close()
			return nil, stageFailure(inspectStage, err)
		}
		linked.close()
		entry = linked.info
	}
	if !isPlainDirectory(entry) || !os.SameFile(entry, child) {
		root.Close()
		return nil, errSelectionChanged
	}
	return &searchLevel{path: parentPath, root: root}, nil
}

// release releases what the level holds. A borrowed root is left alone.
func (l *searchLevel) release() {
	if l.root != nil && !l.borrowed {
		_ = l.root.Close()
	}
}

// selectProject turns a held directory that has a .mandala entry into the
// selected project. entry is the observation of that entry the caller selected
// on, and the state directory acquired for it must be that entry. The
// project directory and its ancestors are verified protected first, and the
// state directory when it is acquired. On success the ownership of the root
// passes to the returned project.
func (l *searchLevel) selectProject(entry os.FileInfo) (*project, error) {
	if l.root == nil {
		return nil, errSelectionChanged
	}
	l.borrowed = true
	p := &project{root: l.path, proj: l.root}
	if err := p.verifyProjectTrust(); err != nil {
		p.Close()
		l.root = nil
		return nil, err
	}
	if err := p.openStateDirectory(entry); err != nil {
		p.Close()
		l.root = nil
		return nil, err
	}
	return p, nil
}
