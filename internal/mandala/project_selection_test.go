package mandala

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests in this file protect the selection contract (S-01, S-02): a
// command operates on the project it observed and on nothing else. The
// project a path leads to is decided by an eager observation of the directory
// and confirmed by the handle that is retained for the operation; a directory
// that is swapped in between is refused, never used. Every fixture is
// synthetic and lives in t.TempDir. None of these tests run in parallel: they
// replace package seams and restore them in t.Cleanup.

// selectionDiagnostic is the exact stderr of a command that refuses because a
// directory changed between the observation that selected it and the open
// that would have retained it. It is the existing diagnostic of a project
// directory that changed while opening; selection adds no new text.
const selectionDiagnostic = "mandala: E_STATE_INVALID: project directory changed while opening\n"

// selectionFixture is a project under test, a decoy project whose state no
// operation may touch, and a directory two levels inside the project for
// discovery from below.
type selectionFixture struct {
	base    string
	project string
	decoy   string
	deep    string
}

func newSelectionFixture(t *testing.T) selectionFixture {
	t.Helper()
	base := t.TempDir()
	f := selectionFixture{
		base:    base,
		project: newReproProject(t, filepath.Join(base, "project"), "goal A", "alpha"),
		decoy:   newReproProject(t, filepath.Join(base, "decoy"), "goal B", "decoy-cell", "decoy-second"),
		deep:    filepath.Join(base, "project", "nested", "deep"),
	}
	if err := os.MkdirAll(f.deep, 0700); err != nil {
		t.Fatalf("create %s: %v", f.deep, err)
	}
	return f
}

// selectionPath is one way of naming the project: the invocation directory
// and the leading command arguments.
type selectionPath struct {
	name   string
	locate func(t *testing.T, f selectionFixture) (start string, args []string)
}

var selectionPaths = []selectionPath{
	{name: "cwd", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
		return f.project, nil
	}},
	{name: "subdirectory", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
		return f.deep, nil
	}},
	{name: "relative override", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
		return f.base, []string{"--project", "project"}
	}},
	{name: "relative override from inside", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
		return f.deep, []string{"--project", filepath.Join("..", "..")}
	}},
	{name: "absolute override", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
		return f.decoy, []string{"--project", f.project}
	}},
	{name: "symlinked start", locate: func(t *testing.T, f selectionFixture) (string, []string) {
		t.Helper()
		link := selectionSymlink(t, f, f.deep)
		return link, nil
	}},
	{name: "symlinked override", locate: func(t *testing.T, f selectionFixture) (string, []string) {
		t.Helper()
		link := selectionSymlink(t, f, f.project)
		return f.base, []string{"--project", link}
	}},
}

// selectionSymlink creates a symlink to target below base and skips the test
// when symlinks are unavailable.
func selectionSymlink(t *testing.T, f selectionFixture, target string) string {
	t.Helper()
	requireSymlinks(t, f.base)
	link := filepath.Join(f.base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s to %s: %v", link, target, err)
	}
	return link
}

// selectionCleanTarget returns the project under test when a clean over the
// selection path names it, and "" otherwise: clean does not discover, it
// names its invocation directory or the override alone.
func selectionCleanTarget(t *testing.T, f selectionFixture, start string, args []string) string {
	t.Helper()
	path := start
	if len(args) > 1 && args[0] == "--project" {
		path = args[1]
		if !filepath.IsAbs(path) {
			path = filepath.Join(start, path)
		}
	}
	resolved, err := canonicalDirectory(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	project, err := canonicalDirectory(f.project)
	if err != nil {
		t.Fatalf("resolve %s: %v", f.project, err)
	}
	if resolved != project {
		return ""
	}
	return f.project
}

// requireSearchOnlyUnlocked restores read permission on a directory that
// requireSearchOnly locked, so that its entries can be listed again.
func unlockSearchOnly(t *testing.T, locked string) {
	t.Helper()
	if err := os.Chmod(locked, 0700); err != nil {
		t.Fatalf("restore %s: %v", locked, err)
	}
}

type selectionKind uint8

const (
	selectionRead selectionKind = iota
	selectionWrite
	selectionPreview
	selectionClean
)

// selectionOp is one operation of the matrix.
type selectionOp struct {
	name string
	kind selectionKind
	// command returns the operation's own arguments, after --project.
	command func(t *testing.T) []string
	// shows is what a read must render, and expect is what a write must
	// leave in the state of the selected project.
	shows, expect string
}

func selectionCommand(args ...string) func(*testing.T) []string {
	return func(*testing.T) []string { return args }
}

func selectionBatch(dryRun bool) func(*testing.T) []string {
	return func(t *testing.T) []string {
		t.Helper()
		input := writeBatchFile(t, batchDocument(batchAdd("beta")))
		if dryRun {
			return []string{"batch", "--dry-run", "--file", input}
		}
		return []string{"batch", "--file", input}
	}
}

var selectionOps = []selectionOp{
	{name: "status", kind: selectionRead, shows: `"goal A"`, command: selectionCommand("status", "--json")},
	{name: "gaps", kind: selectionRead, shows: `"alpha"`, command: selectionCommand("gaps", "--json")},
	{name: "show", kind: selectionRead, shows: `"goal A"`, command: selectionCommand("show", "--json")},
	{name: "add", kind: selectionWrite, expect: `"beta"`, command: selectionCommand("add", "beta")},
	{name: "mark", kind: selectionWrite, expect: `"status": "done"`, command: selectionCommand("mark", "alpha", "done")},
	{name: "done", kind: selectionWrite, expect: `"status": "done"`, command: selectionCommand("done", "alpha")},
	{name: "batch apply", kind: selectionWrite, expect: `"beta"`, command: selectionBatch(false)},
	{name: "batch --dry-run", kind: selectionPreview, shows: "required gaps: 1 -> 2\n", command: selectionBatch(true)},
	{name: "clean", kind: selectionClean, command: selectionCommand("clean")},
}

// run performs the operation from start over the selection path arguments.
func (op selectionOp) run(t *testing.T, start string, args []string) (int, string, string) {
	t.Helper()
	full := append(append([]string{}, args...), op.command(t)...)
	var out, diagnostics bytes.Buffer
	code := run(full, start, strings.NewReader(""), &out, &diagnostics, "test")
	return code, out.String(), diagnostics.String()
}

// verify checks that a successful run acted on the project under test. before
// is the state file of that project from before the run; start and args are
// the selection path the operation ran over.
func (op selectionOp) verify(t *testing.T, contract string, f selectionFixture, before stateFileSnapshot, start string, args []string, code int, out, diagnostics string) {
	t.Helper()
	if code != 0 && !(op.kind == selectionRead && code == 1) {
		t.Errorf("%s: %s: exit=%d stdout=%q stderr=%q", contract, op.name, code, out, diagnostics)
	}
	if op.kind != selectionRead && op.kind != selectionPreview && (out != "" || diagnostics != "") {
		t.Errorf("%s: %s: exit=%d stdout=%q stderr=%q", contract, op.name, code, out, diagnostics)
	}
	switch op.kind {
	case selectionRead:
		if diagnostics != "" || !strings.Contains(out, op.shows) || strings.Contains(out, "goal B") || strings.Contains(out, "decoy-cell") {
			t.Errorf("%s: %s rendered another project than the selected one: exit=%d stdout=%q stderr=%q", contract, op.name, code, out, diagnostics)
		}
	case selectionWrite:
		after := snapshotStateFile(t, before.path)
		if !strings.Contains(string(after.data), op.expect) {
			t.Errorf("%s: %s did not update the selected project: %s", contract, op.name, after.data)
		}
	case selectionPreview:
		if diagnostics != "" || !strings.Contains(out, op.shows) || strings.Contains(out, "decoy-cell") {
			t.Errorf("%s: %s previewed another project than the selected one: exit=%d stdout=%q stderr=%q", contract, op.name, code, out, diagnostics)
		}
		before.requireUnchanged(t, contract+"; "+op.name+" saved the state")
	case selectionClean:
		target := selectionCleanTarget(t, f, start, args)
		if target == "" {
			if out != "" || diagnostics != "" {
				t.Errorf("%s: clean without a target wrote output: stdout=%q stderr=%q", contract, out, diagnostics)
			}
			before.requireUnchanged(t, contract+"; clean without a target touched a project")
			return
		}
		requireCleanAtOrigin(t, contract, target, code, out, diagnostics)
	}
}

// selectionAttempt records one swap performed inside the selection seam.
type selectionAttempt struct {
	runs int
	err  error
	move stateFixtureSwap
}

// withSelectionSwap runs swap in the selection seam, once, for the first
// acquisition match selects: between the eager observation of a directory
// and the open that would retain it. The hook may run on another goroutine,
// so it reports failure through the attempt instead of calling t.Fatal.
func withSelectionSwap(t *testing.T, match func(parent *os.Root, name string) bool, swap func(*stateFixtureSwap) error) *selectionAttempt {
	t.Helper()
	attempt := &selectionAttempt{}
	opener := openSelectionRoot
	openSelectionRoot = func(parent *os.Root, name string) (*os.Root, error) {
		if attempt.runs == 0 && match(parent, name) {
			attempt.runs++
			attempt.err = swap(&attempt.move)
		}
		return opener(parent, name)
	}
	t.Cleanup(func() { openSelectionRoot = opener })
	return attempt
}

// requirePerformed checks that the seam ran exactly once and verifies any
// refusal before the caller takes the swapped-path assertions. It reports
// whether the swap was performed.
func (a *selectionAttempt) requirePerformed(t *testing.T, contract string, verifyRefusal func()) bool {
	t.Helper()
	if a.runs != 1 {
		t.Fatalf("%s: the selection seam ran the swap %d time(s), want 1", contract, a.runs)
	}
	a.move.requireSwapSucceeded(t, contract, a.err, verifyRefusal)
	return a.move.refusal == nil
}

// swapProjectForDecoy moves the project under test to base/moved and moves
// the decoy project into its place, so that the path selected a moment ago
// leads to another project now.
func swapProjectForDecoy(swap *stateFixtureSwap, f selectionFixture) error {
	if moved, err := swap.move(f.project, filepath.Join(f.base, "moved")); !moved {
		return err
	}
	return swap.replace(f.decoy, f.project)
}

// stageDecoyState copies the decoy's state file, with a fixed mtime, into a
// staged state directory that can take the place of another, and returns the
// snapshots to compare against afterwards.
func stageDecoyState(t *testing.T, f selectionFixture) (staged, decoyBefore stateFileSnapshot) {
	t.Helper()
	fixStateMtime(t, batchStatePath(f.decoy), rebindFixed)
	copyStateFile(t, batchStatePath(f.decoy), filepath.Join(f.base, "stage", "state.json"), rebindFixed)
	return snapshotStateFile(t, filepath.Join(f.base, "stage", "state.json")), snapshotStateFile(t, batchStatePath(f.decoy))
}

// swapStateForDecoy moves the project's .mandala to .mandala.old and moves
// the staged decoy state directory into its place.
func swapStateForDecoy(swap *stateFixtureSwap, f selectionFixture, stage string) error {
	return rebindStateDirectory(swap, f.project, filepath.Join(f.decoy, ".mandala"), stage, false)
}

// TestSelectionMatrixOperatesOnSelectedProject is the stable control of the
// matrix: every operation, over every selection path, acts on the project
// the path names and leaves another project alone. An explicit override is
// the exact project even when the invocation directory is a project itself;
// without one the nearest project is discovered from the start upward.
func TestSelectionMatrixOperatesOnSelectedProject(t *testing.T) {
	const contract = "an operation did not act on the selected project alone"
	for _, op := range selectionOps {
		for _, path := range selectionPaths {
			t.Run(op.name+" / "+path.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				start, args := path.locate(t, f)
				before := snapshotStateFile(t, batchStatePath(f.project))
				decoyBefore := snapshotStateFile(t, batchStatePath(f.decoy))
				code, out, diagnostics := op.run(t, start, args)
				op.verify(t, contract, f, before, start, args, code, out, diagnostics)
				decoyBefore.requireUnchanged(t, contract+"; "+op.name+" over "+path.name+" touched another project")
			})
		}
	}
}

// TestSelectionRefusesProjectSwappedBeforeFirstRetainedOpen swaps the
// candidate project for another project between the observation that
// selected it and the first open that would retain it. No operation may
// select, read, update or clean the project that took its place: the command
// refuses with the existing diagnostic, and both projects keep their state.
func TestSelectionRefusesProjectSwappedBeforeFirstRetainedOpen(t *testing.T) {
	const contract = "selection retained a project other than the one it observed"
	for _, op := range selectionOps {
		for _, path := range selectionPaths {
			t.Run(op.name+" / "+path.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				start, args := path.locate(t, f)
				if op.kind == selectionClean && selectionCleanTarget(t, f, start, args) == "" {
					t.Skipf("clean names its exact invocation directory; %s names none", path.name)
				}
				before := snapshotStateFile(t, batchStatePath(f.project))
				decoyBefore := snapshotStateFile(t, batchStatePath(f.decoy))
				projectIdentity := directoryIdentity(t, f.project)
				observed, err := canonicalDirectory(f.project)
				if err != nil {
					t.Fatalf("resolve %s: %v", f.project, err)
				}
				attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool {
					return parent == nil && name == observed
				}, func(swap *stateFixtureSwap) error { return swapProjectForDecoy(swap, f) })
				code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
					return op.run(t, start, args)
				})
				if !attempt.requirePerformed(t, contract, func() {
					// The move was refused: nothing was swapped and the
					// operation ran on the project it observed.
					op.verify(t, contract, f, before, start, args, code, out, diagnostics)
					decoyBefore.requireUnchanged(t, contract)
				}) {
					return
				}
				requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
				moved := filepath.Join(f.base, "moved")
				// The observed project was not used.
				own := before
				own.path = batchStatePath(moved)
				own.requireUnchanged(t, contract+"; "+op.name+" used the project it had observed after the swap")
				requireSameDirectory(t, contract+"; "+op.name+" removed the project it had observed", moved, projectIdentity)
				requireOnlyStateFile(t, moved)
				// The project at the selected path was not used either.
				foreign := decoyBefore
				foreign.path = batchStatePath(f.project)
				requireUnmovedForeignState(t, contract+"; "+op.name+" used the project that took the observed path", foreign, foreign)
			})
		}
	}
}

// TestSelectionRefusesStateDirectorySwappedBeforeFirstRetainedOpen swaps the
// .mandala entry that was observed for another state directory between that
// observation and the rooted open that would retain it. No operation may
// read, update or clean the directory that took its place.
func TestSelectionRefusesStateDirectorySwappedBeforeFirstRetainedOpen(t *testing.T) {
	const contract = "selection retained a state directory other than the .mandala entry it observed"
	for _, op := range selectionOps {
		for _, path := range selectionPaths {
			t.Run(op.name+" / "+path.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				start, args := path.locate(t, f)
				if op.kind == selectionClean && selectionCleanTarget(t, f, start, args) == "" {
					t.Skipf("clean names its exact invocation directory; %s names none", path.name)
				}
				staged, decoyBefore := stageDecoyState(t, f)
				before := snapshotStateFile(t, batchStatePath(f.project))
				pinnedDir := directoryIdentity(t, filepath.Join(f.project, ".mandala"))
				stage := filepath.Join(f.base, "stage")
				attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool {
					return parent != nil && name == ".mandala"
				}, func(swap *stateFixtureSwap) error { return swapStateForDecoy(swap, f, stage) })
				code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
					return op.run(t, start, args)
				})
				if !attempt.requirePerformed(t, contract, func() {
					op.verify(t, contract, f, before, start, args, code, out, diagnostics)
					staged.requireUnchanged(t, contract)
					decoyBefore.requireUnchanged(t, contract)
				}) {
					return
				}
				requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
				// The state directory that was observed keeps its own state file.
				old := filepath.Join(f.project, ".mandala.old")
				own := before
				own.path = filepath.Join(old, "state.json")
				own.requireUnchanged(t, contract+"; "+op.name+" used the state directory it had observed after the swap")
				requireSameDirectory(t, contract+"; "+op.name+" removed the state directory it had observed", old, pinnedDir)
				requireNoStateTempFiles(t, contract, old)
				requireDirEntries(t, contract, old, []string{"state.json"})
				// The directory that took the observed entry keeps its own.
				foreign := staged
				foreign.path = batchStatePath(f.project)
				requireUnmovedForeignState(t, contract+"; "+op.name+" used the state directory that took the observed entry", foreign, decoyBefore)
				requireDirEntries(t, contract, f.project, []string{".mandala", ".mandala.old", "nested"})
			})
		}
	}
}

// TestDiscoveryRefusesStartDirectorySwappedBeforeItsParentOpens swaps a
// directory the discovery already holds for another directory at its path,
// at the moment the parent is opened to continue the search. The parent must
// prove that it still contains the held directory under the name it was
// reached through; otherwise the search refuses instead of continuing
// through a directory that is no longer the one it came from. Clean is not
// among the operations: it names an exact target and walks no ancestor.
func TestDiscoveryRefusesStartDirectorySwappedBeforeItsParentOpens(t *testing.T) {
	const contract = "discovery continued through a directory that was no longer the one it held"
	ops := []selectionOp{selectionOps[0], selectionOps[3]}         // status, add
	paths := []selectionPath{selectionPaths[1], selectionPaths[5]} // subdirectory, symlinked start
	for _, op := range ops {
		for _, path := range paths {
			for _, swapped := range []string{"start directory", "intermediate ancestor"} {
				t.Run(op.name+" / "+path.name+" / "+swapped, func(t *testing.T) {
					f := newSelectionFixture(t)
					start, args := path.locate(t, f)
					before := snapshotStateFile(t, batchStatePath(f.project))
					// The ancestor swap needs a replacement with the same child name.
					if err := os.MkdirAll(filepath.Join(f.base, "stage", "nested", "deep"), 0700); err != nil {
						t.Fatal(err)
					}
					held, opened := f.deep, filepath.Join(f.project, "nested")
					replacement := ""
					if swapped == "intermediate ancestor" {
						held, replacement = opened, filepath.Join(f.base, "stage", "nested")
					}
					heldIdentity := directoryIdentity(t, held)
					observed, err := canonicalDirectory(opened)
					if err != nil {
						t.Fatalf("resolve %s: %v", opened, err)
					}
					attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool {
						return parent == nil && name == observed
					}, func(swap *stateFixtureSwap) error {
						if moved, err := swap.move(held, held+"-moved"); !moved {
							return err
						}
						if replacement != "" {
							return swap.replace(replacement, held)
						}
						return os.Mkdir(held, 0700)
					})
					code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
						return op.run(t, start, args)
					})
					if !attempt.requirePerformed(t, contract, func() {
						op.verify(t, contract, f, before, start, args, code, out, diagnostics)
					}) {
						return
					}
					requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
					requireSameDirectory(t, contract+"; "+op.name+" removed the directory discovery held", held+"-moved", heldIdentity)
					before.requireUnchanged(t, contract+"; "+op.name+" wrote through a directory that was no longer held")
				})
			}
		}
	}
}

// TestDiscoveryFollowsALinkedEntryThatLeadsToTheHeldDirectory is the other
// side of the containment proof: the entry of the parent that leads to the
// held directory is followed, as every path component is, so a link that
// leads to the directory discovery holds lets discovery continue through it.
// Only an entry that leads elsewhere refuses, which the test above covers.
// On Windows a junction at the start of the walk is such a linked entry,
// which project_junction_windows_test.go covers natively.
func TestDiscoveryFollowsALinkedEntryThatLeadsToTheHeldDirectory(t *testing.T) {
	const contract = "discovery refused a linked entry that led to the directory it held"
	ops := []selectionOp{selectionOps[0], selectionOps[3]}         // status, add
	paths := []selectionPath{selectionPaths[1], selectionPaths[5]} // subdirectory, symlinked start
	for _, op := range ops {
		for _, path := range paths {
			t.Run(op.name+" / "+path.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				requireSymlinks(t, f.base)
				start, args := path.locate(t, f)
				before := snapshotStateFile(t, batchStatePath(f.project))
				openParent, err := canonicalDirectory(filepath.Join(f.project, "nested"))
				if err != nil {
					t.Fatalf("resolve the parent of the start directory: %v", err)
				}
				heldIdentity := directoryIdentity(t, f.deep)
				moved := filepath.Join(f.base, "held-start")
				attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool {
					return parent == nil && name == openParent
				}, func(swap *stateFixtureSwap) error {
					if linked, err := swap.move(f.deep, moved); !linked {
						return err
					}
					return os.Symlink(moved, f.deep)
				})
				code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
					return op.run(t, start, args)
				})
				if !attempt.requirePerformed(t, contract, func() {
					op.verify(t, contract, f, before, start, args, code, out, diagnostics)
				}) {
					return
				}
				op.verify(t, contract, f, before, start, args, code, out, diagnostics)
				requireSameDirectory(t, contract+"; "+op.name+" lost the directory discovery held", moved, heldIdentity)
			})
		}
	}
}

// TestDiscoverySelectsNearestProject is the nearer-candidate control of the
// discovery: a project nested in another one is the project selected from
// inside it, and the outer project is left alone.
func TestDiscoverySelectsNearestProject(t *testing.T) {
	const contract = "discovery selected a farther project over the nearest one"
	base := t.TempDir()
	// The inner project is initialized first: init refuses to nest a project
	// below an existing boundary, and discovery must still take the nearest.
	inner := newReproProject(t, filepath.Join(base, "outer", "inner"), "goal inner", "inner-cell")
	outer := newReproProject(t, filepath.Join(base, "outer"), "goal outer", "outer-cell")
	deep := filepath.Join(inner, "deep")
	if err := os.Mkdir(deep, 0700); err != nil {
		t.Fatal(err)
	}
	outerBefore := snapshotStateFile(t, batchStatePath(outer))
	innerBefore := snapshotStateFile(t, batchStatePath(inner))
	f := selectionFixture{base: base, project: inner, decoy: outer, deep: deep}
	status, add := selectionOps[0], selectionOps[3]
	code, out, diagnostics := status.run(t, deep, nil)
	if code != 0 && code != 1 {
		t.Fatalf("%s: status: exit=%d stdout=%q stderr=%q", contract, code, out, diagnostics)
	}
	if !strings.Contains(out, `"goal inner"`) || strings.Contains(out, "goal outer") {
		t.Errorf("%s: status from %s rendered %q", contract, deep, out)
	}
	code, out, diagnostics = add.run(t, deep, nil)
	add.verify(t, contract, f, innerBefore, deep, nil, code, out, diagnostics)
	outerBefore.requireUnchanged(t, contract+"; add from the nested project touched the outer project")
}

// TestSelectionStopsAtInvalidNearestBoundary keeps the nearest-.mandala
// rule: an entry that is not a plain directory ends the search with the
// existing refusal, and a valid project above it is neither used nor
// consulted.
func TestSelectionStopsAtInvalidNearestBoundary(t *testing.T) {
	const contract = "selection skipped an invalid nearest .mandala entry"
	for _, variant := range []string{"regular file", "symlink to a state directory"} {
		for _, named := range []selectionPath{
			{name: "discovery from below", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
				return filepath.Join(f.project, "near", "sub"), nil
			}},
			{name: "explicit override", locate: func(_ *testing.T, f selectionFixture) (string, []string) {
				return f.base, []string{"--project", filepath.Join(f.project, "near")}
			}},
		} {
			t.Run(variant+" / "+named.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				start, args := named.locate(t, f)
				near := filepath.Join(f.project, "near")
				if err := os.MkdirAll(filepath.Join(near, "sub"), 0700); err != nil {
					t.Fatal(err)
				}
				if variant == "regular file" {
					if err := os.WriteFile(filepath.Join(near, ".mandala"), []byte("not a directory\n"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Symlink(filepath.Join(f.decoy, ".mandala"), filepath.Join(near, ".mandala")); err != nil {
						t.Skipf("symlink unavailable: %v", err)
					}
				}
				observed, err := canonicalDirectory(near)
				if err != nil {
					t.Fatalf("resolve %s: %v", near, err)
				}
				want := fmt.Sprintf("mandala: E_STATE_INVALID: %q is not a regular directory\n", filepath.Join(observed, ".mandala"))
				before := snapshotStateFile(t, batchStatePath(f.project))
				decoyBefore := snapshotStateFile(t, batchStatePath(f.decoy))
				for _, op := range []selectionOp{selectionOps[0], selectionOps[3], selectionOps[4], selectionOps[7], selectionOps[8]} {
					code, out, diagnostics := op.run(t, start, args)
					if op.kind == selectionClean && named.name == "discovery from below" {
						// clean names its exact target, which has no .mandala
						// entry: nothing to clean is a success.
						if code != 0 || out != "" || diagnostics != "" {
							t.Errorf("%s: clean below the invalid entry: exit=%d stdout=%q stderr=%q", contract, code, out, diagnostics)
						}
						continue
					}
					requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
				}
				// Load names an exact target too: the invalid entry is refused there.
				_, err = loadStateReproBounded(t, contract, near)
				requireProblem(t, contract+"; Load", err, "E_STATE_INVALID", fmt.Sprintf("%q is not a regular directory", filepath.Join(observed, ".mandala")))
				before.requireUnchanged(t, contract+"; the project above the invalid entry was written")
				decoyBefore.requireUnchanged(t, contract+"; the symlinked state directory was written")
			})
		}
	}
}

// TestDiscoveryCrossesSearchOnlyAncestor keeps the search-only support: an
// ancestor that can only be searched is crossed by observation, and the
// project above it is still found and used.
func TestDiscoveryCrossesSearchOnlyAncestor(t *testing.T) {
	const contract = "discovery did not cross an ancestor that can only be searched"
	requireSearchOnly(t, t.TempDir())
	status, add := selectionOps[0], selectionOps[3]
	for _, start := range []string{"below the ancestor", "at the ancestor"} {
		t.Run(start, func(t *testing.T) {
			base := newReproProject(t, filepath.Join(t.TempDir(), "base"), "goal A", "alpha")
			before := snapshotStateFile(t, batchStatePath(base))
			locked := filepath.Join(base, "locked")
			if err := os.MkdirAll(filepath.Join(locked, "start"), 0700); err != nil {
				t.Fatal(err)
			}
			requireSearchOnly(t, locked)
			from := filepath.Join(locked, "start")
			if start == "at the ancestor" {
				from = locked
			}
			f := selectionFixture{base: base, project: base, deep: from}
			code, out, diagnostics := status.run(t, from, nil)
			status.verify(t, contract, f, before, from, nil, code, out, diagnostics)
			code, out, diagnostics = add.run(t, from, nil)
			add.verify(t, contract, f, before, from, nil, code, out, diagnostics)
		})
	}
	workingDirectorySearchOnlyAncestor(t)
}

// TestSearchOnlyDirectoryWithBoundaryKeepsOpenFailure pins that a directory
// that can only be searched is never taken as the project, even when it
// holds a valid boundary: the state needs an operational root, and the
// ordinary open failure stands.
func TestSearchOnlyDirectoryWithBoundaryKeepsOpenFailure(t *testing.T) {
	const contract = "discovery took a directory it can only search as the project"
	locked, err := canonicalDirectory(newReproProject(t, filepath.Join(t.TempDir(), "locked"), "goal A", "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotStateFile(t, batchStatePath(locked))
	requireSearchOnly(t, locked)
	_, openErr := os.OpenRoot(locked)
	if !errors.Is(openErr, fs.ErrPermission) {
		t.Fatalf("%s: OpenRoot of the search-only directory returned %v", contract, openErr)
	}
	// The diagnostic names the resolved path, as the ordinary open failure does.
	want := "mandala: E_IO: open project directory: " + openErr.Error() + "\n"
	for _, op := range []selectionOp{selectionOps[0], selectionOps[3], selectionOps[8]} {
		code, out, diagnostics := op.run(t, locked, nil)
		requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
	}
	before.requireUnchanged(t, contract)
	unlockSearchOnly(t, locked)
	requireOnlyStateFile(t, locked)
}

// TestSearchOnlyAncestorRejectsALinkedBoundary keeps the no-follow rule of
// the boundary entry where the entry is observed by path: a search-only
// ancestor whose .mandala entry is a link to a directory is an invalid
// nearest boundary, as it is in a readable directory, and the project the
// link leads to is neither selected nor changed.
func TestSearchOnlyAncestorRejectsALinkedBoundary(t *testing.T) {
	const contract = "discovery followed a linked .mandala entry of a search-only ancestor"
	requireSearchOnly(t, t.TempDir())
	requireSymlinks(t, t.TempDir())
	base := t.TempDir()
	locked, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "locked"), "goal A", "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	start := filepath.Join(locked, "start")
	if err := os.Mkdir(start, 0700); err != nil {
		t.Fatal(err)
	}
	// The linked boundary leads to a directory that holds a state file of
	// its own, so that following the link would find a valid boundary.
	elsewhere := newReproProject(t, filepath.Join(base, "elsewhere"), "goal B", "beta")
	aside := filepath.Join(locked, ".mandala-own")
	if err := os.Rename(filepath.Join(locked, ".mandala"), aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, ".mandala"), filepath.Join(locked, ".mandala")); err != nil {
		t.Fatal(err)
	}
	before := snapshotStateFile(t, filepath.Join(aside, "state.json"))
	foreignBefore := snapshotStateFile(t, batchStatePath(elsewhere))
	requireSearchOnly(t, locked)
	want := "mandala: E_STATE_INVALID: \"" + filepath.Join(locked, ".mandala") + "\" is not a regular directory\n"
	for _, op := range []selectionOp{selectionOps[0], selectionOps[3]} {
		code, out, diagnostics := op.run(t, start, nil)
		requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
	}
	unlockSearchOnly(t, locked)
	before.requireUnchanged(t, contract)
	foreignBefore.requireUnchanged(t, contract+"; the linked project was changed")
}

// A search-only directory that holds a valid boundary needs an operational
// root, and the root the seam opens must be the directory the search observed.
// The swap below moves the observed boundary into another directory and that
// directory under the observed path, so that the boundary alone would still
// confirm: only the comparison with the observed directory refuses it.
func TestSearchOnlyDirectoryWithBoundaryRefusesTheDirectorySwappedBeforeItsOpen(t *testing.T) {
	const contract = "discovery took another directory for a search-only project"
	for _, op := range []selectionOp{selectionOps[0], selectionOps[3]} {
		t.Run(op.name, func(t *testing.T) {
			base := t.TempDir()
			locked, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "locked"), "goal A", "alpha"))
			if err != nil {
				t.Fatal(err)
			}
			impostor, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "impostor"), "goal B", "decoy-cell"))
			if err != nil {
				t.Fatal(err)
			}
			start := filepath.Join(locked, "start")
			if err := os.Mkdir(start, 0700); err != nil {
				t.Fatal(err)
			}
			before := snapshotStateFile(t, batchStatePath(locked))
			foreign := snapshotStateFile(t, batchStatePath(impostor))
			requireSearchOnly(t, locked)
			movedDirectory := filepath.Join(base, "locked-moved")
			observedBoundary := filepath.Join(base, "boundary-observed")
			foreignBoundary := filepath.Join(base, "boundary-foreign")
			opens := 0
			attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool {
				if parent != nil || name != locked {
					return false
				}
				// The first open of the search-only directory is the one that
				// finds it search-only; the swap belongs to the open that
				// takes it as the project.
				opens++
				return opens == 2
			}, func(swap *stateFixtureSwap) error {
				// The search-only permission served its purpose once the level
				// was recorded; the fixture identifies what it moves by
				// reading it.
				if err := os.Chmod(locked, 0700); err != nil {
					return err
				}
				steps := [][2]string{
					{filepath.Join(locked, ".mandala"), observedBoundary},
					{filepath.Join(impostor, ".mandala"), foreignBoundary},
					{observedBoundary, filepath.Join(impostor, ".mandala")},
				}
				for _, step := range steps {
					if performed, err := swap.move(step[0], step[1]); !performed {
						return err
					}
				}
				if performed, err := swap.move(locked, movedDirectory); !performed {
					return err
				}
				return swap.replace(impostor, locked)
			})
			code, out, diagnostics := op.run(t, start, nil)
			if !attempt.requirePerformed(t, contract, func() {
				requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
				before.requireUnchanged(t, contract)
				foreign.requireUnchanged(t, contract)
			}) {
				return
			}
			requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
			// The observed boundary now sits inside the other directory, which
			// sits under the observed path. Its state was not read or written
			// as the selected project's, and the other state was not touched.
			before.requireUnchanged(t, contract)
			foreignMoved := foreign
			foreignMoved.path = filepath.Join(foreignBoundary, "state.json")
			foreignMoved.requireUnchanged(t, contract)
		})
	}
}

// observationInterposer sits around the eager observation of a directory
// during selection. Tests use it to make an observation fail or to report a
// directory other than the one held, which is what a swap between two
// observations of a search-only ancestor looks like from the outside.
type observationInterposer func(path string, observation *directoryObservation, err error) (*directoryObservation, error)

func withObservationInterposer(t *testing.T, interpose observationInterposer) {
	t.Helper()
	observer := observeDirectory
	observeDirectory = func(path string) (*directoryObservation, error) {
		observation, err := observer(path)
		return interpose(path, observation, err)
	}
	t.Cleanup(func() { observeDirectory = observer })
}

// observeOtherDirectory is an interposer that reports another directory in
// place of the one observed. It must be built before it is installed.
func observeOtherDirectory(t *testing.T, other string) observationInterposer {
	t.Helper()
	observation, err := observeDirectory(other)
	if err != nil {
		t.Fatalf("observe %s: %v", other, err)
	}
	observation.close()
	return func(_ string, observed *directoryObservation, err error) (*directoryObservation, error) {
		if err != nil {
			return nil, err
		}
		observed.close()
		return &directoryObservation{info: observation.info}, nil
	}
}

// failingObservation is an interposer whose observation fails.
func failingObservation(_ *testing.T, _ string) observationInterposer {
	return func(_ string, observation *directoryObservation, _ error) (*directoryObservation, error) {
		observation.close()
		return nil, errors.New("observation refused")
	}
}

// TestDiscoveryRefusesUnconfirmedSearchOnlyAncestor exercises the hybrid
// refusal: an ancestor that can only be searched is compared by observation,
// and only a failed observation or a mismatch refuses. Each variant breaks
// one observation of the walk from a start directory below the search-only
// ancestor.
func TestDiscoveryRefusesUnconfirmedSearchOnlyAncestor(t *testing.T) {
	const contract = "discovery relied on a search-only ancestor it could not confirm"
	requireSearchOnly(t, t.TempDir())
	status, add := selectionOps[0], selectionOps[3]
	variants := []struct {
		name string
		// observed is the directory whose nth observation (1-based) is
		// replaced by the interposer that build returns.
		observed func(locked, start string) string
		nth      int
		build    func(t *testing.T, other string) observationInterposer
		want     string
	}{
		{name: "named child is another directory", nth: 2, build: observeOtherDirectory, want: selectionDiagnostic,
			observed: func(_, start string) string { return start }},
		{name: "ancestor is another directory at its second observation", nth: 2, build: observeOtherDirectory, want: selectionDiagnostic,
			observed: func(locked, _ string) string { return locked }},
		{name: "observation fails", nth: 2, build: failingObservation, want: "mandala: E_IO: inspect project directory: observation refused\n",
			observed: func(_, start string) string { return start }},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			base := newReproProject(t, filepath.Join(t.TempDir(), "base"), "goal A", "alpha")
			before := snapshotStateFile(t, batchStatePath(base))
			locked := filepath.Join(base, "locked")
			start := filepath.Join(locked, "start")
			if err := os.MkdirAll(start, 0700); err != nil {
				t.Fatal(err)
			}
			other := newReproProject(t, filepath.Join(t.TempDir(), "other"), "goal B", "decoy-cell")
			otherBefore := snapshotStateFile(t, batchStatePath(other))
			requireSearchOnly(t, locked)
			// Selection observes canonical paths; the start may be behind a
			// symlinked system temporary directory.
			target, err := canonicalDirectory(variant.observed(locked, start))
			if err != nil {
				t.Fatal(err)
			}
			replace := variant.build(t, other)
			seen := 0
			withObservationInterposer(t, func(path string, observation *directoryObservation, err error) (*directoryObservation, error) {
				if path != target {
					return observation, err
				}
				seen++
				if seen != variant.nth {
					return observation, err
				}
				return replace(path, observation, err)
			})
			for _, op := range []selectionOp{status, add} {
				// Each operation gets its own replaced observation.
				seen = 0
				code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
					return op.run(t, start, nil)
				})
				if seen < variant.nth {
					t.Fatalf("%s: %s: %s was observed %d time(s); the replaced observation never happened", contract, op.name, target, seen)
				}
				requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, variant.want)
				before.requireUnchanged(t, contract+"; "+op.name+" wrote through an unconfirmed ancestor")
				otherBefore.requireUnchanged(t, contract+"; "+op.name+" wrote another project")
			}
		})
	}
}

// TestSearchOnlyExactTargetKeepsPresenceDecision is the MINOR-B control: an
// exact target that can only be searched decides about its .mandala entry by
// observation alone. Ordinary absence keeps the absence contract of each
// command, an invalid entry keeps the invalid-boundary refusal, and a valid
// boundary still needs an operational root.
func TestSearchOnlyExactTargetKeepsPresenceDecision(t *testing.T) {
	const contract = "an exact target that can only be searched lost its presence decision"
	requireSearchOnly(t, t.TempDir())
	status, add, clean := selectionOps[0], selectionOps[3], selectionOps[8]
	noProject := "mandala: E_NO_PROJECT: no .mandala project found\n"

	t.Run("ordinary absence", func(t *testing.T) {
		base := t.TempDir()
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		requireSearchOnly(t, locked)
		for _, op := range []selectionOp{status, add} {
			code, out, diagnostics := op.run(t, base, []string{"--project", "locked"})
			requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, noProject)
		}
		code, out, diagnostics := clean.run(t, base, []string{"--project", "locked"})
		requireCleanAtOrigin(t, contract, locked, code, out, diagnostics)
		requireLoadOpenFailure(t, contract, locked)
		unlockSearchOnly(t, locked)
		requireDirEntries(t, contract, locked, nil)
	})

	// The entry is observed without following it: a link to a directory
	// is an invalid boundary, as the rooted observation of a readable
	// directory reports it, not a valid boundary behind an open failure.
	for _, variant := range []string{"regular file", "symbolic link to a directory"} {
		t.Run("invalid boundary / "+variant, func(t *testing.T) {
			base := t.TempDir()
			locked := filepath.Join(base, "locked")
			if err := os.Mkdir(locked, 0700); err != nil {
				t.Fatal(err)
			}
			if variant == "regular file" {
				if err := os.WriteFile(filepath.Join(locked, ".mandala"), []byte("not a directory\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				requireSymlinks(t, base)
				if err := os.Symlink(filepath.Join(base, "elsewhere"), filepath.Join(locked, ".mandala")); err != nil {
					t.Fatal(err)
				}
			}
			requireSearchOnly(t, locked)
			resolved, err := canonicalDirectory(locked)
			if err != nil {
				t.Fatal(err)
			}
			want := "mandala: E_STATE_INVALID: \"" + filepath.Join(resolved, ".mandala") + "\" is not a regular directory\n"
			for _, op := range []selectionOp{status, add, clean} {
				code, out, diagnostics := op.run(t, base, []string{"--project", "locked"})
				requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
			}
			requireLoadOpenFailure(t, contract, locked)
		})
	}

	t.Run("valid boundary", func(t *testing.T) {
		base := t.TempDir()
		locked, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "locked"), "goal A", "alpha"))
		if err != nil {
			t.Fatal(err)
		}
		before := snapshotStateFile(t, batchStatePath(locked))
		requireSearchOnly(t, locked)
		_, openErr := os.OpenRoot(locked)
		if !errors.Is(openErr, fs.ErrPermission) {
			t.Fatalf("%s: OpenRoot of the search-only directory returned %v", contract, openErr)
		}
		want := "mandala: E_IO: open project directory: " + openErr.Error() + "\n"
		for _, op := range []selectionOp{status, add, clean} {
			code, out, diagnostics := op.run(t, base, []string{"--project", filepath.Join(base, "locked")})
			requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
		}
		requireLoadOpenFailure(t, contract, locked)
		before.requireUnchanged(t, contract)
		unlockSearchOnly(t, locked)
		requireOnlyStateFile(t, locked)
	})
	workingDirectorySearchOnlyExactTarget(t)
}

// requireLoadOpenFailure pins that Load, which needs an operational root,
// keeps the ordinary open failure for a directory that can only be searched,
// whatever its .mandala entry means: no absence or boundary classification.
func requireLoadOpenFailure(t *testing.T, contract, locked string) {
	t.Helper()
	_, err := loadStateReproBounded(t, contract, locked)
	if err == nil || isProblem(err, "E_NO_PROJECT") || isProblem(err, "E_STATE_INVALID") {
		t.Errorf("%s: Load of the search-only directory returned err %v", contract, err)
	}
}

// TestInternalSelectionAPIsRefuseSwappedDirectories covers the common
// internal APIs: Load, Clean and selectProject refuse a project or state
// directory swapped before the first retained open, and nothing of either
// project is used.
func TestInternalSelectionAPIsRefuseSwappedDirectories(t *testing.T) {
	const contract = "an internal API used a directory other than the one it observed"
	swaps := []struct {
		name  string
		match func(observed string) func(parent *os.Root, name string) bool
		swap  func(swap *stateFixtureSwap, f selectionFixture, stage string) error
	}{
		{name: "project directory",
			match: func(observed string) func(parent *os.Root, name string) bool {
				return func(parent *os.Root, name string) bool { return parent == nil && name == observed }
			},
			swap: func(swap *stateFixtureSwap, f selectionFixture, _ string) error { return swapProjectForDecoy(swap, f) }},
		{name: "state directory",
			match: func(string) func(parent *os.Root, name string) bool {
				return func(parent *os.Root, name string) bool { return parent != nil && name == ".mandala" }
			},
			swap: func(swap *stateFixtureSwap, f selectionFixture, stage string) error {
				return swapStateForDecoy(swap, f, stage)
			}},
	}
	for _, swap := range swaps {
		for _, api := range []string{"Load", "Clean", "selectProject"} {
			t.Run(api+" / "+swap.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				staged, decoyBefore := stageDecoyState(t, f)
				before := snapshotStateFile(t, batchStatePath(f.project))
				stage := filepath.Join(f.base, "stage")
				observed, err := canonicalDirectory(f.project)
				if err != nil {
					t.Fatal(err)
				}
				attempt := withSelectionSwap(t, swap.match(observed), func(s *stateFixtureSwap) error { return swap.swap(s, f, stage) })
				var failure error
				selectedReturned := false
				switch api {
				case "Load":
					_, failure = loadStateReproBounded(t, contract, f.project)
				case "Clean":
					failure = withinSelectionDeadline(t, contract, func() error { return Clean(f.project, "") })
				default:
					got := withinSelectionDeadline(t, contract, func() selectionOutcome {
						selected, err := selectProject(f.deep, "")
						return selectionOutcome{selected: selected, err: err}
					})
					selectedReturned = got.selected != nil
					if got.selected != nil {
						got.selected.Close()
					}
					failure = got.err
				}
				if !attempt.requirePerformed(t, contract, func() {
					if failure != nil {
						t.Errorf("%s: %s refused although nothing was swapped: %v", contract, api, failure)
					}
					// Nothing moved: the selection must still succeed and
					// neither the selected nor a foreign state may change.
					// Clean removes the selected state by contract, so its
					// own state is not required to be unchanged here.
					if api == "selectProject" && !selectedReturned {
						t.Errorf("%s: selectProject returned no project although nothing was swapped", contract)
					}
					if api != "Clean" {
						before.requireUnchanged(t, contract)
					}
					staged.requireUnchanged(t, contract)
					decoyBefore.requireUnchanged(t, contract)
				}) {
					return
				}
				if api == "selectProject" && selectedReturned {
					t.Errorf("%s: selectProject returned a project", contract)
				}
				requireProblem(t, contract+"; "+api, failure, "E_STATE_INVALID", "project directory changed while opening")
				own := before
				if swap.name == "project directory" {
					own.path = batchStatePath(filepath.Join(f.base, "moved"))
					own.requireUnchanged(t, contract+"; "+api+" used the directory it had observed")
					foreign := decoyBefore
					foreign.path = batchStatePath(f.project)
					requireUnmovedForeignState(t, contract+"; "+api+" used the project that took its place", foreign, foreign)
					return
				}
				own.path = filepath.Join(f.project, ".mandala.old", "state.json")
				own.requireUnchanged(t, contract+"; "+api+" used the state directory it had observed")
				foreign := staged
				foreign.path = batchStatePath(f.project)
				requireUnmovedForeignState(t, contract+"; "+api+" used the state directory that took its place", foreign, decoyBefore)
			})
		}
	}
}

// requireProblem fails the test unless err is the problem with the code and
// the message.
func requireProblem(t *testing.T, contract string, err error, code, message string) {
	t.Helper()
	var p *Problem
	if !errors.As(err, &p) || p.Code != code || p.Message != message {
		t.Errorf("%s: want %s %q, got %v", contract, code, message, err)
	}
}

// withinSelectionDeadline runs operation with a deadline; selection seams
// that are replaced for a test must not be able to hang it.
func withinSelectionDeadline[T any](t *testing.T, contract string, operation func() T) T {
	t.Helper()
	type outcome struct{ value T }
	done := make(chan outcome, 1)
	go func() { done <- outcome{operation()} }()
	select {
	case got := <-done:
		return got.value
	case <-time.After(stateReproLimit):
		t.Fatalf("%s: the operation did not return within %v", contract, stateReproLimit)
		var zero T
		return zero
	}
}

// selectionOutcome carries a selectProject result through a deadline.
type selectionOutcome struct {
	selected *project
	err      error
}

// TestInitRefusesDirectoriesSwappedBeforeFirstRetainedOpen covers init: a
// project or state directory swapped before the first retained open fails
// init before any state or Git write, and nothing is created or published
// into the directory that took the place.
func TestInitRefusesDirectoriesSwappedBeforeFirstRetainedOpen(t *testing.T) {
	const contract = "init continued on a directory other than the one it observed"
	cases := []struct {
		name     string
		boundary bool // the target already holds an empty .mandala directory
		// swapped is the directory swapped in the seam: the project before its
		// first open, or the state directory before its first rooted open
		// (after creation when the boundary was absent).
		swapped string
	}{
		{name: "project directory / boundary absent", swapped: "project directory"},
		{name: "project directory / boundary present", boundary: true, swapped: "project directory"},
		{name: "state directory / boundary present", boundary: true, swapped: "state directory"},
		{name: "state directory / after creation", swapped: "state directory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			target := filepath.Join(base, "target")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			f := selectionFixture{base: base, project: target, decoy: newReproProject(t, filepath.Join(base, "decoy"), "goal B", "decoy-cell")}
			if c.boundary {
				if err := os.Mkdir(filepath.Join(target, ".mandala"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			staged, decoyBefore := stageDecoyState(t, f)
			stage := filepath.Join(base, "stage")
			observed, err := canonicalDirectory(target)
			if err != nil {
				t.Fatal(err)
			}
			match := func(parent *os.Root, name string) bool { return parent == nil && name == observed }
			swap := func(swap *stateFixtureSwap) error { return swapProjectForDecoy(swap, f) }
			if c.swapped == "state directory" {
				match = func(parent *os.Root, name string) bool { return parent != nil && name == ".mandala" }
				swap = func(swap *stateFixtureSwap) error { return swapStateForDecoy(swap, f, stage) }
			}
			attempt := withSelectionSwap(t, match, swap)
			code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
				return runTestCommand(target, "init", "goal A")
			})
			if !attempt.requirePerformed(t, contract, func() {
				// Nothing was swapped: init ran to its normal end.
				if code != 0 || out != "" || diagnostics != "" {
					t.Errorf("%s: init: exit=%d stdout=%q stderr=%q", contract, code, out, diagnostics)
				}
				requireStateExists(t, target)
			}) {
				return
			}
			requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
			switch c.swapped {
			case "project directory":
				moved := filepath.Join(base, "moved")
				if c.boundary {
					// The observed project keeps its boundary, and the boundary
					// keeps nothing.
					requireDirEntries(t, contract+"; init wrote into the observed boundary after the swap", filepath.Join(moved, ".mandala"), nil)
				} else {
					requireAbsent(t, contract+"; init created state in the directory it had observed after the swap", filepath.Join(moved, ".mandala"))
				}
				foreign := decoyBefore
				foreign.path = batchStatePath(target)
				requireUnmovedForeignState(t, contract+"; init wrote into the project that took the observed path", foreign, foreign)
			case "state directory":
				old := filepath.Join(target, ".mandala.old")
				requireDirEntries(t, contract+"; init published into the state directory it had observed after the swap", old, nil)
				foreign := staged
				foreign.path = batchStatePath(target)
				requireUnmovedForeignState(t, contract+"; init published into the state directory that took the observed entry", foreign, decoyBefore)
				requireDirEntries(t, contract, target, []string{".mandala", ".mandala.old"})
			}
		})
	}
}
