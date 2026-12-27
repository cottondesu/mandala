package mandala

import (
	"errors"
	"fmt"
	"io"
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
	p, err := selectExactProject(projectPath(start.path, override))
	if isProblem(err, "E_NO_PROJECT") {
		return nil, problem("E_NO_PROJECT", "no .mandala project found")
	}
	return p, err
}

// projectPath is the exact path an override names. A relative override is
// resolved against the invocation directory start.
func projectPath(start, override string) string {
	path := override
	if !filepath.IsAbs(path) {
		path = filepath.Join(start, path)
	}
	return path
}

// selectExactProject selects the project at the exact path, state directory
// included, for the paths that name their target: an override, and clean.
// A directory that can only be searched yields its presence decision by
// observation alone.
func selectExactProject(path string) (*project, error) {
	return selectExactProjectAt(path, false)
}

// selectExactProjectAt is selectExactProject for a path that optionally is
// the working directory of the process, in which case it is bound to that
// before its first observation.
func selectExactProjectAt(path string, bindCWD bool) (*project, error) {
	p, err := selectCandidateProjectAt(path, bindCWD)
	if err != nil {
		return nil, selectionFailure(presenceOfUnopenable(err))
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
	return selectCandidateProjectAt(path, false)
}

// selectCandidateProjectAt acquires the exact directory that path names as a
// project root, without its state directory: the command with an exact
// target decides what a .mandala entry means. The path is validated and
// resolved first; the result of that is a path and the identity of the
// directory found there. The directory is then observed eagerly, compared
// with that identity when one was established for the path, opened through
// the selection seam, and the root is returned only when it has the observed
// identity.
//
// A directory that cannot be opened for a permission reason can only be
// searched. No root is taken for it: the error is an *unopenableCandidate
// that keeps the ordinary open failure, and the caller either needs a root
// and reports that failure, or decides about the boundary by observation
// alone with presenceOfUnopenable. That decision comes only after the
// observation matched the established identity.
func selectCandidateProjectAt(path string, bindCWD bool) (*project, error) {
	root, proj, observation, openErr := openInitialDirectory(path, bindCWD)
	if observation != nil {
		observation.close()
		return nil, &unopenableCandidate{path: root, err: openErr}
	}
	if openErr != nil {
		return nil, selectionFailure(openErr)
	}
	return &project{root: root, proj: proj}, nil
}

// unopenableCandidate reports a project directory that could not be opened as
// a root for a permission reason, so that it can only be searched. Its text
// is the ordinary open failure.
type unopenableCandidate struct {
	path string
	err  error
}

func (c *unopenableCandidate) Error() string {
	return "open project directory: " + c.err.Error()
}

func (c *unopenableCandidate) Unwrap() error { return c.err }

// presenceOfUnopenable decides, for a candidate directory that can only be
// searched, what its .mandala entry means, by observation alone: no entry is
// an ordinary absence and an entry that is not a plain directory is an
// invalid boundary. A valid boundary still needs an operational root, so the
// open failure stands. Any other error is returned unchanged.
func presenceOfUnopenable(err error) error {
	var candidate *unopenableCandidate
	if !errors.As(err, &candidate) {
		return err
	}
	entry, observeErr := observeEntry(filepath.Join(candidate.path, ".mandala"))
	if observeErr != nil {
		if errors.Is(observeErr, fs.ErrNotExist) {
			return problem("E_NO_PROJECT", "project directory %q is missing", filepath.Join(candidate.path, ".mandala"))
		}
		return fmt.Errorf("inspect project directory: %w", observeErr)
	}
	entry.close()
	if !isPlainDirectory(entry.info) {
		return problem("E_STATE_INVALID", "%q is not a regular directory", filepath.Join(candidate.path, ".mandala"))
	}
	return candidate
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
// spelling of the path is returned with the root, or with the observation
// when the directory can only be searched, so that the caller holds the name
// of the directory that was resolved, not the name it was given.
func openInitialDirectory(path string, bindCWD bool) (string, *os.Root, *directoryObservation, error) {
	root, validated, err := resolveProjectDirectory(path)
	if err != nil {
		return "", nil, nil, err
	}
	expected, err := validatedProjectIdentity(validated, bindCWD)
	if err != nil {
		return "", nil, nil, selectionFailure(err)
	}
	proj, observation, openErr := openObservedDirectory(root, "open project directory", "inspect project directory", expected)
	return root, proj, observation, openErr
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
	p, err := selectExactProjectAt(projectPath(start, override), override == "" && bindCWD)
	if isProblem(err, "E_NO_PROJECT") {
		return nil
	}
	if err != nil {
		return err
	}
	defer p.Close()
	return p.clean()
}

// clean removes state.json, and the .mandala directory when that leaves it
// empty, only through the handles the project opened. Before state.json is
// removed, the .mandala entry of the held project directory is compared with
// the held state directory: when the entry no longer leads to the state
// directory that was read, nothing is removed from the project and the
// command refuses. When the entry changes after that comparison, state.json
// has already been removed through the held state directory, the removal of
// the .mandala entry from the project is refused, and the command refuses
// the same way.
//
// The last removal is by the name .mandala through the held project
// directory and is not recursive: it removes an empty directory and unlinks
// a file or a link, and the operating system refuses a directory that is not
// empty. The comparison before it is an observation at one moment, not a
// lock, so the entry that occupies the name at the moment of the removal is
// the one removed. The final removal acts only on the name .mandala directly below the project directory; the state file inside it was already removed through the held state directory before this point.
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
	directory, err := p.dir.Open(".")
	if err != nil {
		return fmt.Errorf("inspect project directory after cleanup: %w", err)
	}
	entries, readErr := directory.ReadDir(1)
	closeErr := directory.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("inspect project directory after cleanup: %w", readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close project directory after cleanup: %w", closeErr)
	}
	if len(entries) == 0 {
		if err := p.confirmStateDirectory(); err != nil {
			return err
		}
		if err := p.proj.Remove(".mandala"); err != nil {
			return fmt.Errorf("remove empty project directory: %w", err)
		}
	}
	return nil
}

// afterStateRemoval is called by clean once state.json has been removed
// through the held state directory and before the state directory is
// inspected for other entries. Tests replace it to act in that interval.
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
// it has the observed identity. When path cannot be opened for a permission
// reason it can only be searched: nothing is opened, the observation is
// returned together with the open error, and the caller decides what that
// means. Any other failure is reported under openStage when the open failed
// and under inspectStage when an observation did; an empty stage leaves the
// error as it is.
func openObservedDirectory(path, openStage, inspectStage string, expected os.FileInfo) (*os.Root, *directoryObservation, error) {
	observation, err := observeDirectory(path)
	if err != nil {
		return nil, nil, stageFailure(inspectStage, err)
	}
	if !isPlainDirectory(observation.info) {
		observation.close()
		return nil, nil, errSelectionChanged
	}
	if expected != nil && !os.SameFile(observation.info, expected) {
		observation.close()
		return nil, nil, errSelectionChanged
	}
	root, openErr := openSelectionRoot(nil, path)
	if openErr != nil {
		if errors.Is(openErr, fs.ErrPermission) {
			return nil, observation, openErr
		}
		observation.close()
		return nil, nil, stageFailure(openStage, openErr)
	}
	defer observation.close()
	opened, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, nil, stageFailure(inspectStage, err)
	}
	if !os.SameFile(opened, observation.info) {
		root.Close()
		return nil, nil, errSelectionChanged
	}
	return root, nil, nil
}

func stageFailure(stage string, err error) error {
	if stage == "" {
		return err
	}
	return fmt.Errorf("%s: %w", stage, err)
}

// searchLevel is one directory on the way from a project up to the file
// system root. A directory that can be read is held as an os.Root, owned by
// the level or borrowed from the caller. A directory that can only be
// searched is held by an eager observation of its path alone; no operational
// root is ever taken for it.
type searchLevel struct {
	path     string
	root     *os.Root
	observed *directoryObservation
	borrowed bool // root belongs to the caller and is not released
}

// holdSearchLevel takes hold of the directory at path for a search. The
// level holds the canonical spelling of the path under which the directory
// was acquired.
func holdSearchLevel(path string, bindCWD bool) (*searchLevel, error) {
	canonical, root, observation, err := openInitialDirectory(path, bindCWD)
	level := &searchLevel{path: canonical}
	switch {
	case root != nil:
		level.root = root
	case observation != nil:
		// A directory that can only be searched is held by its observation;
		// the open failure is reported when a boundary is found in it.
		level.observed = observation
	case err != nil:
		return nil, selectionFailure(err)
	default:
		return nil, errSelectionChanged
	}
	return level, nil
}

// identity returns the identity of the held directory as it is held.
func (l *searchLevel) identity() (os.FileInfo, error) {
	if l.root != nil {
		return l.root.Stat(".")
	}
	if l.observed != nil {
		return l.observed.info, nil
	}
	return nil, errSelectionChanged
}

// entry observes the named entry of the held directory without following a
// link at that entry: through the root when the directory is held as one, by
// an eager observation of the path when it is only searched.
func (l *searchLevel) entry(name string) (os.FileInfo, error) {
	if l.root != nil {
		return l.root.Lstat(name)
	}
	observation, err := observeEntry(filepath.Join(l.path, name))
	if err != nil {
		return nil, err
	}
	observation.close()
	return observation.info, nil
}

// parent takes hold of the parent of the held directory and proves on the
// way that the parent still contains, under the name the child was reached
// through, the directory the child stands for. A readable parent is held as
// a root and the proof is its own entry for the child: a plain entry must
// be the directory the child was opened as, and a link is followed by its
// path, as the path to the child goes through it, and must lead to that
// directory. A rooted stat cannot make that proof for a link that leads out
// of the parent, which os.Root refuses to follow.
// A parent that can only be searched is held by observations alone: the named
// child and the parent are observed eagerly and compared with what is held,
// and the parent is observed again before it is relied upon. Only a failed
// observation or a mismatch refuses; errors are staged as in
// openObservedDirectory.
func (l *searchLevel) parent(openStage, inspectStage string) (*searchLevel, error) {
	parentPath, base := filepath.Dir(l.path), filepath.Base(l.path)
	child, err := l.identity()
	if err != nil {
		return nil, stageFailure(inspectStage, err)
	}
	root, observation, err := openObservedDirectory(parentPath, openStage, inspectStage, nil)
	if err == nil {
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
	if observation == nil {
		return nil, err
	}
	// From here on the parent can only be searched: err is its permission
	// failure, and no operational root is taken for it.
	held := true
	defer func() {
		if held {
			observation.close()
		}
	}()
	entry, err := observeDirectory(l.path)
	if err != nil {
		return nil, stageFailure(inspectStage, err)
	}
	defer entry.close()
	if !isPlainDirectory(entry.info) || !os.SameFile(entry.info, child) {
		return nil, errSelectionChanged
	}
	again, err := observeDirectory(parentPath)
	if err != nil {
		return nil, stageFailure(inspectStage, err)
	}
	defer again.close()
	if !os.SameFile(again.info, observation.info) {
		return nil, errSelectionChanged
	}
	held = false
	return &searchLevel{path: parentPath, observed: observation}, nil
}

// release releases what the level holds. A borrowed root is left alone.
func (l *searchLevel) release() {
	if l.root != nil && !l.borrowed {
		_ = l.root.Close()
	}
	if l.observed != nil {
		l.observed.close()
	}
}

// selectProject turns a held directory that has a .mandala entry into the
// selected project. entry is the observation of that entry the caller selected
// on, and the state directory acquired for it must be that entry. A directory
// that is only searched needs an operational root first; it is opened through
// the selection seam and must be the directory the level observed. When it
// cannot be opened, the ordinary open failure is kept. On success the
// ownership of the root passes to the returned project.
func (l *searchLevel) selectProject(entry os.FileInfo) (*project, error) {
	if l.root == nil {
		root, err := openSelectionRoot(nil, l.path)
		if err != nil {
			return nil, fmt.Errorf("open project directory: %w", err)
		}
		opened, err := root.Stat(".")
		if err != nil {
			root.Close()
			return nil, fmt.Errorf("inspect project directory: %w", err)
		}
		if !os.SameFile(opened, l.observed.info) {
			root.Close()
			return nil, errSelectionChanged
		}
		l.root = root
		l.observed.close()
		l.observed = nil
	}
	l.borrowed = true
	p := &project{root: l.path, proj: l.root}
	if err := p.openStateDirectory(entry); err != nil {
		p.Close()
		l.root = nil
		return nil, err
	}
	return p, nil
}
