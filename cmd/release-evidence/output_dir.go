package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Permissions of everything this collector creates, applied at creation and
// never changed afterwards. On POSIX the evidence directory is 0700 and every
// file in it 0600: they list the modified and untracked file names of the
// checkout. Windows instead creates the directory with a protected DACL
// that its artifacts inherit.
const (
	evidenceDirPerm  fs.FileMode = 0o700
	evidenceFilePerm fs.FileMode = 0o600
)

var errUnsupportedPathForm = errors.New("unsupported path form")

// outputDir is the evidence directory of one run, pinned by handles. Once it
// is established every write goes through child, an *os.Root opened on the
// directory itself, so a later change of the published path cannot redirect
// the writes. verify reports whether that path still leads there.
type outputDir struct {
	path       string        // published value of -output: filepath.Join(parentPath, base)
	parentPath string        // resolved output parent
	base       string        // final component of path
	chain      []os.FileInfo // identity of every level from the anchor to parentPath, taken from opened handles
	parent     *os.Root      // pinned output parent
	child      *os.Root      // pinned evidence directory, opened through parent
	childID    os.FileInfo   // identity of the evidence directory, from child

	// establishmentVerified records whether the platform rule was evaluated
	// and held when the directory was established. It is false on a platform
	// the design has no rule for yet. By itself it changes no behaviour.
	establishmentVerified bool

	// bindingErr is latched once the published path was observed not to lead
	// to child any more. It is never cleared.
	bindingErr error
}

// outputSetupHooks are invocation-local failure-injection points of
// establishOutputDir for tests. Production passes an empty value.
type outputSetupHooks struct {
	beforeParentWalk func(parentPath string) error
	afterMkdir       func(parent *os.Root, base string) error
}

// createOutputDir makes the evidence directory and returns it pinned by
// handles (see establishOutputDir). The caller owns the result and must
// Close it.
func createOutputDir(path, repoRoot string) (*outputDir, error) {
	return establishOutputDir(path, repoRoot, outputSetupHooks{})
}

// establishOutputDir creates the evidence directory at path, which must be a
// new directory directly below an existing, trusted parent and outside the
// source root. Nothing is written before the directory is established. On
// success the returned outputDir holds the parent and the new directory open;
// on failure every handle is closed. Nothing is ever deleted by name, so a
// refusal late in the sequence may leave an empty directory behind.
//
// A build that cannot verify the ACLs of the output path refuses here
// without looking at any path.
func establishOutputDir(path, repoRoot string, hooks outputSetupHooks) (*outputDir, error) {
	if errACLVerifierUnavailable != nil {
		return nil, errACLVerifierUnavailable
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	parentPath, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil, fmt.Errorf("output parent must already exist: %w", err)
	}
	base := filepath.Base(abs)
	o := &outputDir{
		path:       filepath.Join(parentPath, base),
		parentPath: parentPath,
		base:       base,
	}

	if hooks.beforeParentWalk != nil {
		if err := hooks.beforeParentWalk(parentPath); err != nil {
			return nil, err
		}
	}

	// The output must be outside the source root, lexically.
	compareRoot, compareOutput := root, o.path
	if runtime.GOOS == "windows" {
		compareRoot, compareOutput = strings.ToLower(root), strings.ToLower(o.path)
	}
	rel, err := filepath.Rel(compareRoot, compareOutput)
	if err != nil && (runtime.GOOS != "windows" || strings.EqualFold(filepath.VolumeName(compareRoot), filepath.VolumeName(compareOutput))) {
		return nil, err
	}
	if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))) {
		return nil, fmt.Errorf("-output %s is inside the source root %s; evidence must be written outside it", o.path, root)
	}

	established := false
	defer func() {
		if !established {
			_ = o.Close()
		}
	}()
	if err := establishmentTrust(o, root, hooks); err != nil {
		return nil, err
	}
	established = true
	return o, nil
}

// prepareParent walks down from the anchor and checks the source identity
// before the platform establishment code creates anything.
func (o *outputDir) prepareParent(repoRoot string, checkAncestor func(*os.Root, os.FileInfo) error) error {
	parent, err := walkOutputParent(o.parentPath, func(_ int, opened *os.Root, fi os.FileInfo) error {
		if checkAncestor != nil {
			if err := checkAncestor(opened, fi); err != nil {
				return err
			}
		}
		o.chain = append(o.chain, fi)
		return nil
	})
	if err != nil {
		return o.untrustedParent(err)
	}
	o.parent = parent
	return o.rejectSourceInside(repoRoot)
}

func (o *outputDir) untrustedParent(err error) error {
	return fmt.Errorf("-output parent %s is not a trusted directory: %v", o.parentPath, err)
}

func (o *outputDir) mkdirError(err error) error {
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("-output %s already exists; earlier evidence is never overwritten, choose a new unique directory", o.path)
	}
	return rootedPathError(err, "mkdir", o.path)
}

func (o *outputDir) privateDirectoryError(err error) error {
	return fmt.Errorf("-output %s could not be verified as a private directory created by this run: %v; no evidence was written", o.path, err)
}

// openRetainedChild compares the rooted entry against the object held by the
// creation handle. The caller keeps the handle open until this returns.
func (o *outputDir) openRetainedChild(created *os.File) error {
	info, err := created.Stat()
	if err != nil {
		return o.privateDirectoryError(err)
	}
	if !isRealDirectory(info) {
		return o.errChanged()
	}
	return o.openChild(info)
}

// openChild opens the created directory through the pinned parent. The entry
// at base must still be the directory that was created a moment ago.
func (o *outputDir) openChild(created os.FileInfo) error {
	child, info, err := openDirectoryUnder(o.parent, o.base)
	if err != nil {
		if errors.Is(err, errNotRealDirectory) || errors.Is(err, errChangedWhileExamined) {
			return o.errChanged()
		}
		return err
	}
	if !os.SameFile(created, info) {
		_ = child.Close()
		return o.errChanged()
	}
	o.child, o.childID = child, info
	return nil
}

func (o *outputDir) errChanged() error {
	return fmt.Errorf("-output %s changed while it was being created; no evidence was written", o.path)
}

// rejectSourceInside refuses an output parent that is the source root or lies
// below it. The resolved source root is opened and compared by identity with
// the anchor and every recorded level, before anything is created. This is
// not a general check of physical containment.
func (o *outputDir) rejectSourceInside(root string) error {
	source, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("cannot verify the source root: %w", err)
	}
	defer source.Close()
	info, err := source.Stat(".")
	if err != nil {
		return fmt.Errorf("cannot verify the source root: %w", err)
	}
	for _, level := range o.chain {
		if os.SameFile(info, level) {
			return fmt.Errorf("-output %s is inside the source root %s; evidence must be written outside it", o.path, root)
		}
	}
	return nil
}

// Close releases the pinned handles, the evidence directory first and then
// its parent. Calling it more than once is harmless.
func (o *outputDir) Close() error {
	var first error
	if o.child != nil {
		first = o.child.Close()
	}
	if o.parent != nil {
		if err := o.parent.Close(); first == nil {
			first = err
		}
	}
	return first
}

// verify checks that the published path still leads to the pinned directory.
// The identity walk is repeated over the published parent path without the
// owner rule, every level is compared with the recorded one, and the entry at
// base must still be the opened child. Roots opened by the walk are closed
// here; the pinned ones are only borrowed.
//
// A failure, including one that prevents the observation, is latched in
// bindingErr and never cleared: later calls return at once, and a run that
// lost its binding can no longer be PASS. Reports keep going through the
// pinned directory.
func (o *outputDir) verify() {
	if o.bindingErr != nil {
		return
	}
	if err := o.verifyBinding(); err != nil {
		o.bindingErr = fmt.Errorf("output directory binding was lost: the published path %s no longer leads to the directory this run wrote to; files at that path may not be this run's evidence", o.path)
	}
}

func (o *outputDir) verifyBinding() error {
	levels := 0
	root, err := walkOutputParent(o.parentPath, func(n int, _ *os.Root, fi os.FileInfo) error {
		levels = n + 1
		if n >= len(o.chain) || !os.SameFile(fi, o.chain[n]) {
			return errors.New("no longer the directory recorded at establishment")
		}
		return nil
	})
	if err != nil {
		return err
	}
	_ = root.Close()
	if levels != len(o.chain) {
		return fmt.Errorf("%d directory levels, %d recorded", levels, len(o.chain))
	}
	entry, err := o.parent.Lstat(o.base)
	if err != nil {
		return err
	}
	if !isRealDirectory(entry) || !os.SameFile(entry, o.childID) {
		return errors.New("no longer the evidence directory this run wrote to")
	}
	return nil
}

var errNotRealDirectory = errors.New("not a real directory")

// openDirectoryUnder opens name below root and returns it as a root together
// with the identity taken from the opened handle. The entry must be a real
// directory, not a link, and must be the same object that was just stated.
func openDirectoryUnder(root *os.Root, name string) (*os.Root, os.FileInfo, error) {
	entry, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !isRealDirectory(entry) {
		return nil, nil, fmt.Errorf("%w: %s", errNotRealDirectory, name)
	}
	opened, err := root.OpenRoot(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := opened.Stat(".")
	if err != nil {
		_ = opened.Close()
		return nil, nil, err
	}
	if !isRealDirectory(info) || !os.SameFile(entry, info) {
		_ = opened.Close()
		return nil, nil, fmt.Errorf("%w: %s", errChangedWhileExamined, name)
	}
	return opened, info, nil
}

var errChangedWhileExamined = errors.New("changed while it was being examined")

// walkOutputParent walks the resolved directory path parentPath from its
// anchor, every step through a handle: the anchor is opened and stated, then
// each component is stated with a rooted Lstat, must be a real directory, is
// opened as a root, and must have the stated identity. visit borrows the
// opened root and its identity at every level, including the anchor.
// The returned root is the last level and belongs to the caller; every other
// root is closed before returning, whatever the outcome, so that never more
// than two are open at a time. Every level must be readable: opening it as a
// root needs read permission, not only search permission.
func walkOutputParent(parentPath string, visit func(level int, opened *os.Root, fi os.FileInfo) error) (*os.Root, error) {
	anchor, rest, err := splitOutputParent(parentPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", parentPath, err)
	}
	cur, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, err
	}
	info, err := cur.Stat(".")
	if err != nil {
		_ = cur.Close()
		return nil, err
	}
	if err := visit(0, cur, info); err != nil {
		_ = cur.Close()
		return nil, fmt.Errorf("%s: %w", anchor, err)
	}
	if rest == "" {
		return cur, nil // the parent is the anchor itself
	}
	at := anchor
	for level, name := range strings.Split(rest, string(os.PathSeparator)) {
		at = filepath.Join(at, name)
		next, info, err := openDirectoryUnder(cur, name)
		if err != nil {
			_ = cur.Close()
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		if err := visit(level+1, next, info); err != nil {
			_ = next.Close()
			_ = cur.Close()
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		_ = cur.Close()
		cur = next
	}
	return cur, nil
}

// rootedPathError restates an error from a rooted call in the shape the
// by-path call had before, with the operation and the full path, so that
// existing diagnostics are unchanged. Other errors are returned as they are.
func rootedPathError(err error, op, path string) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return &fs.PathError{Op: op, Path: path, Err: pe.Err}
	}
	return err
}

// rootedLinkError is rootedPathError for a rename.
func rootedLinkError(err error, oldPath, newPath string) error {
	var le *os.LinkError
	if errors.As(err, &le) {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: le.Err}
	}
	return err
}
