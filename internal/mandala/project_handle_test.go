package mandala

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests in this file protect handle ownership during selection (S-05).
// The selection owns every provisional root and observation until it hands
// the selected project to the command, and the command owns that project
// until it closes it: nothing the selection opened may stay open after the
// command, whatever its outcome. Each case runs exactly one command with
// the selection seams wrapped by a ledger; afterwards every root the command
// received must report a closed handle, every observation must be released
// (its metadata handle included, where the platform holds one), and, where
// the platform lists the descriptors of the process, none may be newly open.
// None of these tests run in parallel: they replace package seams and
// restore them in t.Cleanup.

// handleObservation is one observation the observation helper returned, with
// the path it was taken of.
type handleObservation struct {
	path        string
	observation *directoryObservation
}

// handleLedger records every root the selection seam returns and every
// observation the observation helper returns while one command runs. The
// ledger keeps the values the command received and no handle of its own.
type handleLedger struct {
	roots        []*os.Root
	observations []handleObservation
}

// withHandleLedger installs the ledger around the selection seam and the two
// observation helpers for one test, and restores them afterwards. It is
// installed after the other seams a test uses, so that it records what the
// command receives from them.
func withHandleLedger(t *testing.T) *handleLedger {
	t.Helper()
	ledger := &handleLedger{}
	opener, observer, entryObserver := openSelectionRoot, observeDirectory, observeEntry
	record := func(path string, observation *directoryObservation, err error) (*directoryObservation, error) {
		if err == nil {
			ledger.observations = append(ledger.observations, handleObservation{path: path, observation: observation})
		}
		return observation, err
	}
	openSelectionRoot = func(parent *os.Root, name string) (*os.Root, error) {
		root, err := opener(parent, name)
		if err == nil {
			ledger.roots = append(ledger.roots, root)
		}
		return root, err
	}
	observeDirectory = func(path string) (*directoryObservation, error) {
		observation, err := observer(path)
		return record(path, observation, err)
	}
	observeEntry = func(path string) (*directoryObservation, error) {
		observation, err := entryObserver(path)
		return record(path, observation, err)
	}
	t.Cleanup(func() {
		openSelectionRoot = opener
		observeDirectory = observer
		observeEntry = entryObserver
	})
	return ledger
}

// metadataHandleIsClosed reports whether a metadata handle answers Stat with
// the closed-handle error of its platform. It applies to the observation
// handles only; an ordinary os.Root keeps its own os.ErrClosed contract.
func metadataHandleIsClosed(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, os.ErrClosed) || closedMetadataHandleError(err)
}

// released reports every recorded root and observation that is still open.
// A root is probed with a stat that would succeed on an open root; an
// observation is released when it says so and, where it holds a metadata
// handle, when that handle is closed.
func (l *handleLedger) released() error {
	var held []string
	for n, root := range l.roots {
		if _, err := root.Stat("."); !errors.Is(err, os.ErrClosed) {
			held = append(held, fmt.Sprintf("root %d (%s) still answers Stat with %v", n, root.Name(), err))
		}
	}
	for n, recorded := range l.observations {
		if !recorded.observation.released {
			held = append(held, fmt.Sprintf("observation %d of %s is not released", n, recorded.path))
		}
		if handle := recorded.observation.handle; handle != nil {
			if _, err := handle.Stat(); !metadataHandleIsClosed(err) {
				held = append(held, fmt.Sprintf("observation %d of %s still holds its metadata handle (%v)", n, recorded.path, err))
			}
		}
	}
	if len(held) == 0 {
		return nil
	}
	return fmt.Errorf("%d handle(s) of the selection were not released: %s", len(held), strings.Join(held, "; "))
}

// requireReleased fails when a root or an observation the command received
// is still open.
func (l *handleLedger) requireReleased(t *testing.T) {
	t.Helper()
	if err := l.released(); err != nil {
		t.Fatal(err)
	}
}

// projectHandleDescriptorIdentity is what a descriptor of the process is
// attached to: device, inode and type, read through the descriptor and not
// through a name.
type projectHandleDescriptorIdentity struct {
	device, inode uint64
	fileType      uint32
}

// projectHandleDescriptorReading is one reading of the open descriptors of
// the test process. A reading that could not be taken records the reason.
type projectHandleDescriptorReading struct {
	identities map[int]projectHandleDescriptorIdentity
	err        error
}

// projectHandleDescriptorLeak compares two readings of the open descriptors
// of the process. A descriptor that is newly open since before, at a new
// number or at a number reused for another object, is a leak. A reading
// that could not be taken makes the check NOT_RUN, and that is an error: a
// check that could not run never passes.
func projectHandleDescriptorLeak(before, after projectHandleDescriptorReading) error {
	switch {
	case before.err != nil:
		return fmt.Errorf("descriptor leak check NOT_RUN: before the command: %w", before.err)
	case after.err != nil:
		return fmt.Errorf("descriptor leak check NOT_RUN: after the command: %w", after.err)
	}
	for fd, identity := range after.identities {
		if previous, ok := before.identities[fd]; !ok || previous != identity {
			return fmt.Errorf("descriptor %d (device %d, inode %d) is newly open: a handle was not closed", fd, identity.device, identity.inode)
		}
	}
	return nil
}

// checkProjectHandlesReleased runs one command and requires afterwards that
// every root and every observation the selection acquired is released and
// that no descriptor of the process is newly open where the platform lists
// them. The handle check runs before the command's own contract is checked,
// so that a contract failure cannot hide a handle that stayed open.
func checkProjectHandlesReleased(t *testing.T, ledger *handleLedger, command func()) {
	t.Helper()
	before := readProjectHandleDescriptors(t)
	command()
	ledger.requireReleased(t)
	requireNoNewProjectHandleDescriptors(t, before)
}

// handleResult is the outcome of the one command a case runs.
type handleResult struct {
	code        int
	stdout      string
	diagnostics string
	err         error // set by the internal APIs
}

// handleCase is one outcome of selection: the one command to run, how to
// check its contract once its handles were found released, and how many
// roots and observations the selection must at least acquire (a case that
// records nothing proves nothing).
type handleCase struct {
	run             func() handleResult
	verify          func(t *testing.T, result handleResult)
	minRoots        int
	minObservations int
}

// handleCLI runs one command of the CLI from start.
func handleCLI(start string, args ...string) handleResult {
	code, out, diagnostics := runTestCommand(start, args...)
	return handleResult{code: code, stdout: out, diagnostics: diagnostics}
}

// handleInternal runs one internal API and records its error.
func handleInternal(command func() error) func() handleResult {
	return func() handleResult { return handleResult{err: command()} }
}

// handleSuccess requires exit code 0, nothing on stderr, and shows in stdout
// (nothing at all when shows is empty).
func handleSuccess(contract string, shows string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		if result.err != nil || result.code != 0 || result.diagnostics != "" {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q err=%v, want exit 0 and nothing on stderr", contract, result.code, result.stdout, result.diagnostics, result.err)
		}
		if shows == "" && result.stdout != "" || shows != "" && !strings.Contains(result.stdout, shows) {
			t.Errorf("%s: stdout=%q, want it to contain %q", contract, result.stdout, shows)
		}
	}
}

// handleRead requires a read that rendered the selected project: exit 0, or
// 1 when required gaps remain, nothing on stderr, and shows in stdout.
func handleRead(contract, shows string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		if result.err != nil || (result.code != 0 && result.code != 1) || result.diagnostics != "" {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q err=%v, want exit 0 or 1 and nothing on stderr", contract, result.code, result.stdout, result.diagnostics, result.err)
		}
		if !strings.Contains(result.stdout, shows) || strings.Contains(result.stdout, "goal B") {
			t.Errorf("%s: stdout=%q, want the selected project (%s)", contract, result.stdout, shows)
		}
	}
}

// handleSaved requires a successful write that left no output and updated
// the state file at path.
func handleSaved(contract, path, shows string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		handleSuccess(contract, "")(t, result)
		if state := string(snapshotStateFile(t, path).data); !strings.Contains(state, shows) {
			t.Errorf("%s: the selected project was not updated: %s", contract, state)
		}
	}
}

// handleRefusal requires the exit code, an empty stdout and the exact stderr.
func handleRefusal(contract string, code int, want string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		requireStateRefusal(t, contract, code, result.stdout, result.diagnostics, want)
	}
}

// handleProblem requires the error of an internal API to be the problem.
func handleProblem(contract, code, message string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		requireProblem(t, contract, result.err, code, message)
	}
}

// handleNoError requires that an internal API succeeded.
func handleNoError(contract, what string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		if result.err != nil {
			t.Errorf("%s: %s: %v", contract, what, result.err)
		}
	}
}

// handleDiagnosticPrefix requires exit 2, an empty stdout and a stderr that
// starts with prefix: the text after it names the platform's own error.
func handleDiagnosticPrefix(contract, prefix string) func(t *testing.T, result handleResult) {
	return func(t *testing.T, result handleResult) {
		t.Helper()
		if result.code != 2 || result.stdout != "" || !strings.HasPrefix(result.diagnostics, prefix) {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q, want exit 2 and stderr starting with %q", contract, result.code, result.stdout, result.diagnostics, prefix)
		}
	}
}

// requireUnreadable makes dir impossible to open for reading, so that a
// state directory below it cannot be acquired, and restores it when the
// test ends. Such a mode needs a file system that enforces it and a user
// that is not root.
func requireUnreadable(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires a non-root user")
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	if root, err := os.OpenRoot(dir); err == nil {
		root.Close()
		t.Skipf("%s stays readable, so mode 0000 is not enforced here", dir)
	}
}

// replaceNthObservation installs an interposer that reports other in place
// of the nth observation (1-based) of path, leaving every other observation
// alone. The interposer must be installed before the ledger.
func replaceNthObservation(t *testing.T, path string, nth int, other string) {
	t.Helper()
	replace := observeOtherDirectory(t, other)
	seen := 0
	withObservationInterposer(t, func(observed string, observation *directoryObservation, err error) (*directoryObservation, error) {
		if observed != path {
			return observation, err
		}
		seen++
		if seen != nth {
			return observation, err
		}
		return replace(observed, observation, err)
	})
}

// canonicalPath resolves path the way selection does, so that expected
// diagnostics and seam matches name the path the command observed.
func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := canonicalDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// handleEmptyDirectory creates an empty directory below the fixture base,
// for an init or an operation without a project.
func handleEmptyDirectory(t *testing.T, f selectionFixture, name string) string {
	t.Helper()
	dir := filepath.Join(f.base, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// requireMovedStateUnchanged requires that the state file snapshot is found
// unchanged at path, which is where a swap moved it.
func requireMovedStateUnchanged(t *testing.T, contract string, before stateFileSnapshot, path string) {
	t.Helper()
	moved := before
	moved.path = path
	moved.requireUnchanged(t, contract)
}

// handleOutcomeCase is one selection outcome: the command a case runs, how
// its result is verified and the least number of roots and observations it
// must record. The platform start files add their cases to the same table.
type handleOutcomeCase struct {
	name  string
	build func(t *testing.T, f selectionFixture) handleCase
}

// TestProjectHandlesReleasedAfterEverySelectionOutcome runs one command per
// outcome of selection and requires every root and observation it acquired
// to be released: on success, on ordinary absence, at the refusal of a
// search-only ancestor, at an invalid boundary, after a project or a state
// directory that changed, when a .mandala appears during init, and when the
// state directory cannot be acquired.
func TestProjectHandlesReleasedAfterEverySelectionOutcome(t *testing.T) {
	const contract = "the selection kept a handle open"
	const noProject = "mandala: E_NO_PROJECT: no .mandala project found\n"
	cases := []handleOutcomeCase{
		{"status selects the project", func(_ *testing.T, f selectionFixture) handleCase {
			return handleCase{
				run:             func() handleResult { return handleCLI(f.project, "status", "--json") },
				verify:          handleRead(contract, `"goal A"`),
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"add saves through the selected state directory", func(_ *testing.T, f selectionFixture) handleCase {
			return handleCase{
				run:             func() handleResult { return handleCLI(f.project, "add", "beta") },
				verify:          handleSaved(contract, batchStatePath(f.project), `"beta"`),
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"discovery from a subdirectory releases every level on the way", func(_ *testing.T, f selectionFixture) handleCase {
			return handleCase{
				run:             func() handleResult { return handleCLI(f.deep, "status", "--json") },
				verify:          handleRead(contract, `"goal A"`),
				minRoots:        4,
				minObservations: 3,
			}
		}},
		{"batch saves once through the selected state directory", func(t *testing.T, f selectionFixture) handleCase {
			input := writeBatchFile(t, batchDocument(batchAdd("beta")))
			return handleCase{
				run:             func() handleResult { return handleCLI(f.project, "batch", "--file", input) },
				verify:          handleSaved(contract, batchStatePath(f.project), `"beta"`),
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"clean removes the state through the held handles", func(_ *testing.T, f selectionFixture) handleCase {
			return handleCase{
				run: handleInternal(func() error { return Clean(f.project, "") }),
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleNoError(contract, "clean")(t, result)
					requireEmptyBoundary(t, contract, f.project)
				},
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"init creates and releases the state directory", func(t *testing.T, f selectionFixture) handleCase {
			fresh, state := handleEmptyDirectory(t, f, "fresh"), newInitState(t)
			return handleCase{
				run: handleInternal(func() error { return Init(fresh, state) }),
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleNoError(contract, "init")(t, result)
					requireStateExists(t, fresh)
					requireOnlyStateFile(t, fresh)
				},
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"init reuses an existing boundary", func(t *testing.T, f selectionFixture) handleCase {
			fresh := handleEmptyDirectory(t, f, "fresh")
			if err := os.Mkdir(filepath.Join(fresh, ".mandala"), 0700); err != nil {
				t.Fatal(err)
			}
			state := newInitState(t)
			return handleCase{
				run: handleInternal(func() error { return Init(fresh, state) }),
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleNoError(contract, "init")(t, result)
					requireStateExists(t, fresh)
					requireOnlyStateFile(t, fresh)
				},
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"init in a Git worktree releases the observations of the Git phase", func(t *testing.T, _ selectionFixture) handleCase {
			requireGit(t)
			repo := initFixtureRepository(t, nil)
			return handleCase{
				run:             func() handleResult { return handleCLI(repo, "init", "goal") },
				verify:          handleSuccess(contract, ""),
				minRoots:        2,
				minObservations: 10,
			}
		}},
		{"status without a project", func(t *testing.T, f selectionFixture) handleCase {
			empty := handleEmptyDirectory(t, f, "empty")
			return handleCase{
				run:             func() handleResult { return handleCLI(empty, "status") },
				verify:          handleRefusal(contract, 2, noProject),
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"clean without a project", func(t *testing.T, f selectionFixture) handleCase {
			empty := handleEmptyDirectory(t, f, "empty")
			return handleCase{
				run:             handleInternal(func() error { return Clean(empty, "") }),
				verify:          handleNoError(contract, "clean without a project"),
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"Load without a project", func(t *testing.T, f selectionFixture) handleCase {
			empty := handleEmptyDirectory(t, f, "empty")
			want := fmt.Sprintf("project directory %q is missing", filepath.Join(canonicalPath(t, empty), ".mandala"))
			return handleCase{
				run:             handleInternal(func() error { _, err := Load(empty); return err }),
				verify:          handleProblem(contract, "E_NO_PROJECT", want),
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"invalid boundary", func(t *testing.T, f selectionFixture) handleCase {
			empty := handleEmptyDirectory(t, f, "empty")
			if err := os.WriteFile(filepath.Join(empty, ".mandala"), []byte("not a directory"), 0600); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("mandala: E_STATE_INVALID: %q is not a regular directory\n", filepath.Join(canonicalPath(t, empty), ".mandala"))
			return handleCase{
				run:             func() handleResult { return handleCLI(empty, "status") },
				verify:          handleRefusal(contract, 2, want),
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"init below an existing boundary", func(_ *testing.T, f selectionFixture) handleCase {
			return handleCase{
				run: func() handleResult {
					return handleCLI(filepath.Join(f.project, "nested"), "init", "goal")
				},
				verify:          handleRefusal(contract, 2, "mandala: E_STATE_INVALID: cannot initialize below an existing .mandala boundary\n"),
				minRoots:        2,
				minObservations: 2,
			}
		}},
		{"search transition through a search-only ancestor", func(t *testing.T, f selectionFixture) handleCase {
			// An ancestor that cannot be opened cannot be verified, so the
			// search is refused at it instead of crossing it by pathname.
			locked := filepath.Join(f.project, "nested", "locked")
			if err := os.Mkdir(locked, 0700); err != nil {
				t.Fatal(err)
			}
			requireSearchOnly(t, locked)
			return handleCase{
				run:             func() handleResult { return handleCLI(locked, "status", "--json") },
				verify:          handleDiagnosticPrefix(contract, searchOnlyRefusal(t, locked)),
				minRoots:        1,
				minObservations: 0,
			}
		}},
		{"search transition refuses an unconfirmed ancestor", func(t *testing.T, f selectionFixture) handleCase {
			locked := filepath.Join(f.base, "locked")
			start := filepath.Join(locked, "start")
			if err := os.MkdirAll(start, 0700); err != nil {
				t.Fatal(err)
			}
			requireSearchOnly(t, locked)
			return handleCase{
				run:             func() handleResult { return handleCLI(start, "status", "--json") },
				verify:          handleDiagnosticPrefix(contract, searchOnlyRefusal(t, locked)),
				minRoots:        1,
				minObservations: 0,
			}
		}},
		{"project identity mismatch", func(t *testing.T, f selectionFixture) handleCase {
			observed := canonicalPath(t, f.project)
			own, decoy := snapshotStateFile(t, batchStatePath(f.project)), snapshotStateFile(t, batchStatePath(f.decoy))
			attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool { return parent == nil && name == observed },
				func(swap *stateFixtureSwap) error { return swapProjectForDecoy(swap, f) })
			return handleCase{
				run: func() handleResult { return handleCLI(f.project, "add", "beta") },
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleRefusal(contract, 2, selectionDiagnostic)(t, result)
					if !attempt.requirePerformed(t, contract, func() {
						// The move was refused: nothing was swapped, and the
						// operation ran on the project it observed.
						handleSaved(contract, batchStatePath(f.project), `"beta"`)(t, result)
						decoy.requireUnchanged(t, contract)
					}) {
						return
					}
					requireMovedStateUnchanged(t, contract+"; add used the project it had observed", own, batchStatePath(filepath.Join(f.base, "moved")))
					requireMovedStateUnchanged(t, contract+"; add used the project that took the observed path", decoy, batchStatePath(f.project))
				},
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"state identity mismatch", func(t *testing.T, f selectionFixture) handleCase {
			staged, decoy := stageDecoyState(t, f)
			own := snapshotStateFile(t, batchStatePath(f.project))
			attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool { return parent != nil && name == ".mandala" },
				func(swap *stateFixtureSwap) error { return swapStateForDecoy(swap, f, filepath.Join(f.base, "stage")) })
			return handleCase{
				run: func() handleResult { return handleCLI(f.project, "add", "beta") },
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleRefusal(contract, 2, "mandala: E_STATE_INVALID: project directory changed while opening\n")(t, result)
					if !attempt.requirePerformed(t, contract, func() {
						// The move was refused: nothing was swapped, and the
						// operation ran on the state directory it observed.
						handleSaved(contract, batchStatePath(f.project), `"beta"`)(t, result)
						staged.requireUnchanged(t, contract)
						decoy.requireUnchanged(t, contract)
					}) {
						return
					}
					requireMovedStateUnchanged(t, contract+"; add used the state directory it had observed", own, filepath.Join(f.project, ".mandala.old", "state.json"))
					foreign := staged
					foreign.path = batchStatePath(f.project)
					requireUnmovedForeignState(t, contract+"; add used the state directory that took the observed entry", foreign, decoy)
				},
				minRoots:        2,
				minObservations: 1,
			}
		}},
		{"init refuses a swapped project", func(t *testing.T, f selectionFixture) handleCase {
			// Two empty directories: init would create the state in whichever
			// it retains, so neither may retain one after the refusal.
			own, decoy := handleEmptyDirectory(t, f, "own"), handleEmptyDirectory(t, f, "decoy-init")
			observed := canonicalPath(t, own)
			attempt := withSelectionSwap(t, func(parent *os.Root, name string) bool { return parent == nil && name == observed },
				func(swap *stateFixtureSwap) error {
					if moved, err := swap.move(own, filepath.Join(f.base, "moved-init")); !moved {
						return err
					}
					return swap.replace(decoy, own)
				})
			return handleCase{
				run: func() handleResult { return handleCLI(own, "init", "goal") },
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleRefusal(contract, 2, selectionDiagnostic)(t, result)
					if !attempt.requirePerformed(t, contract, func() {
						// The move was refused: nothing was swapped, and init
						// created the state in the directory it observed.
						handleSuccess(contract, "")(t, result)
						requireOnlyStateFile(t, own)
					}) {
						return
					}
					requireAbsent(t, contract+"; init used the project it had observed", filepath.Join(f.base, "moved-init", ".mandala"))
					requireAbsent(t, contract+"; init used the project that took the observed path", filepath.Join(own, ".mandala"))
				},
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"init refuses a .mandala appearing during initialization", func(t *testing.T, f selectionFixture) handleCase {
			requireGit(t)
			fresh := handleEmptyDirectory(t, f, "fresh")
			foreignState := filepath.Join(fresh, ".mandala", "state.json")
			fired := false
			original := runGit
			runGit = func(gitPath, directory string, args ...string) (gitCommandResult, error) {
				if !fired {
					fired = true
					if err := os.Mkdir(filepath.Join(fresh, ".mandala"), 0700); err != nil {
						return gitCommandResult{}, err
					}
					if err := os.WriteFile(foreignState, []byte("foreign state\n"), 0600); err != nil {
						return gitCommandResult{}, err
					}
				}
				return original(gitPath, directory, args...)
			}
			t.Cleanup(func() { runGit = original })
			return handleCase{
				run: func() handleResult { return handleCLI(fresh, "init", "goal") },
				verify: func(t *testing.T, result handleResult) {
					t.Helper()
					handleRefusal(contract, 2, "mandala: E_STATE_INVALID: project state directory appeared during initialization\n")(t, result)
					if !fired {
						t.Errorf("%s: the Git phase did not run, so the appearing .mandala was never created", contract)
					}
					requireStateFileBytes(t, contract+"; init published into the directory that appeared", foreignState, []byte("foreign state\n"))
					requireDirEntries(t, contract, filepath.Join(fresh, ".mandala"), []string{"state.json"})
				},
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"the state directory cannot be acquired", func(t *testing.T, f selectionFixture) handleCase {
			requireUnreadable(t, filepath.Join(f.project, ".mandala"))
			return handleCase{
				run:             func() handleResult { return handleCLI(f.project, "status") },
				verify:          handleDiagnosticPrefix(contract, "mandala: E_IO: open project state directory: "),
				minRoots:        1,
				minObservations: 1,
			}
		}},
		{"the state directory cannot be acquired during discovery", func(t *testing.T, f selectionFixture) handleCase {
			requireUnreadable(t, filepath.Join(f.project, ".mandala"))
			return handleCase{
				run:             func() handleResult { return handleCLI(f.deep, "status") },
				verify:          handleDiagnosticPrefix(contract, "mandala: E_IO: open project state directory: "),
				minRoots:        3,
				minObservations: 3,
			}
		}},
	}
	cases = append(cases, startRefusalHandleCases()...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSelectionFixture(t)
			built := tc.build(t, f)
			ledger := withHandleLedger(t)
			var result handleResult
			checkProjectHandlesReleased(t, ledger, func() { result = built.run() })
			if len(ledger.roots) < built.minRoots || len(ledger.observations) < built.minObservations {
				t.Errorf("%s: the selection acquired %d root(s) and %d observation(s), want at least %d and %d",
					contract, len(ledger.roots), len(ledger.observations), built.minRoots, built.minObservations)
			}
			if len(ledger.roots)+len(ledger.observations) == 0 {
				t.Errorf("%s: the selection recorded no handle, so nothing proves it released one", contract)
			}
			built.verify(t, result)
		})
	}
}

// TestProjectHandleLedgerDetectsHeldHandles controls what the per-handle
// part of the handle check relies on: a root that stayed open is reported by
// its probe and a closed one is not; an observation that was not released
// is reported, a released one is not, and releasing twice is harmless. Where
// the platform holds a metadata handle for an observation, the handle alone
// is enough to report it.
func TestProjectHandleLedgerDetectsHeldHandles(t *testing.T) {
	dir := t.TempDir()
	ledger := &handleLedger{}

	root, err := openSelectionRoot(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	ledger.roots = append(ledger.roots, root)
	if err := ledger.released(); err == nil || !strings.Contains(err.Error(), "root 0 (") {
		t.Fatalf("ledger with an open root = %v, want root 0 reported", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("."); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("a closed root answers Stat with %v, want os.ErrClosed: the probe could not tell a closed root from an open one", err)
	}
	if err := ledger.released(); err != nil {
		t.Fatalf("ledger with a closed root = %v, want no held handle", err)
	}

	observation, err := observeDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledger.observations = append(ledger.observations, handleObservation{path: dir, observation: observation})
	if err := ledger.released(); err == nil || !strings.Contains(err.Error(), "observation 0 of "+dir) {
		t.Fatalf("ledger with an unreleased observation = %v, want observation 0 reported", err)
	}
	if observation.handle != nil {
		// The platform holds a metadata handle for the observation. The
		// handle is accounted on its own: an observation that says it is
		// released while its handle is open is still reported.
		observation.released = true
		if err := ledger.released(); err == nil || !strings.Contains(err.Error(), "still holds its metadata handle") {
			t.Fatalf("ledger with a released observation whose metadata handle is open = %v, want the handle reported", err)
		}
		observation.released = false
	}
	observation.close()
	if err := ledger.released(); err != nil {
		t.Fatalf("ledger with everything released = %v, want no held handle", err)
	}
	observation.close()
	if err := ledger.released(); err != nil {
		t.Fatalf("ledger after releasing twice = %v, want no held handle", err)
	}
}

// TestProjectHandleCheckFailsWhenACommandLeaks controls that the handle
// check fails closed: a command that keeps the root the selection handed it
// fails the check, in a process of its own so that the failure cannot be
// caught by the test that caused it.
func TestProjectHandleCheckFailsWhenACommandLeaks(t *testing.T) {
	const marker = "mandala-project-handle-leak-helper"
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == marker {
		// The command under test keeps the root it was handed.
		ledger := withHandleLedger(t)
		checkProjectHandlesReleased(t, ledger, func() {
			if _, err := openSelectionRoot(nil, t.TempDir()); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	exit, stdout, stderr := runProjectHandleHelper(t, "TestProjectHandleCheckFailsWhenACommandLeaks", marker)
	const want = "1 handle(s) of the selection were not released: root 0 ("
	if exit != 1 || !strings.Contains(stdout, want) {
		t.Fatalf("the handle check with a leaked root: exit=%d stdout=%q stderr=%q, want exit 1 and %q reported", exit, stdout, stderr, want)
	}
}

// runProjectHandleHelper runs this test binary with only the test named by
// run, behind the helper marker, in a fresh directory.
func runProjectHandleHelper(t *testing.T, run, marker string) (exit int, stdout, stderr string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^"+run+"$", "--", marker)
	cmd.Dir = t.TempDir()
	cmd.WaitDelay = 30 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); cmd.ProcessState == nil {
		t.Fatalf("launch the helper process: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("the helper process did not exit in time; stdout=%q stderr=%q", out.String(), errb.String())
	}
	return cmd.ProcessState.ExitCode(), out.String(), errb.String()
}
