package mandala

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stateReproLimit bounds every command and Load call made by the state
// reproduction tests (findings csf_63f8d40e3daf9616b9c26584 and
// csf_e9674c91be0e1bf01d5c6ff9), so a regression that blocks fails the test
// instead of hanging the run.
const stateReproLimit = 5 * time.Second

// stateFileSnapshot records everything a state file must keep when a command
// is not allowed to touch it: bytes, mode, mtime, and file identity.
type stateFileSnapshot struct {
	path     string
	data     []byte
	mode     fs.FileMode
	mtime    time.Time
	identity os.FileInfo
}

// snapshotStateFile captures a regular file. It refuses other file types so
// the helper itself can never block on a FIFO.
func snapshotStateFile(t *testing.T, path string) stateFileSnapshot {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("snapshot %s: not a regular file (%v)", path, info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return stateFileSnapshot{path: path, data: data, mode: opened.Mode(), mtime: opened.ModTime(), identity: opened}
}

// requireUnchanged fails the test when the file differs from the snapshot in
// its bytes, mode, mtime, or identity.
func (want stateFileSnapshot) requireUnchanged(t *testing.T, contract string) {
	t.Helper()
	got := snapshotStateFile(t, want.path)
	if !bytes.Equal(got.data, want.data) {
		t.Errorf("%s: %s was rewritten\nbefore=%s\nafter=%s", contract, want.path, want.data, got.data)
	}
	if got.mode != want.mode {
		t.Errorf("%s: %s mode changed: %v -> %v", contract, want.path, want.mode, got.mode)
	}
	if !got.mtime.Equal(want.mtime) {
		t.Errorf("%s: %s mtime changed: %v -> %v", contract, want.path, want.mtime, got.mtime)
	}
	if !os.SameFile(got.identity, want.identity) {
		t.Errorf("%s: %s was replaced: file identity changed", contract, want.path)
	}
}

// requireStateFileBytes fails the test when path does not hold exactly want.
func requireStateFileBytes(t *testing.T, contract, path string, want []byte) {
	t.Helper()
	snapshot := snapshotStateFile(t, path)
	if !bytes.Equal(snapshot.data, want) {
		t.Errorf("%s: %s holds unexpected bytes\nwant=%s\ngot=%s", contract, path, want, snapshot.data)
	}
}

// requireNoStateTempFiles fails the test when dir holds a leftover .state-*
// temporary file, which is what writeState creates before it renames.
func requireNoStateTempFiles(t *testing.T, contract, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".state-") {
			names = append(names, entry.Name())
		}
	}
	if len(names) > 0 {
		t.Errorf("%s: temporary state file left in %s: %v", contract, dir, names)
	}
}

// withSaveStateInterposer runs interpose in place of the save of `mandala
// batch`, add, mark and done. interpose receives the project handle the
// command opened and the real save as its last arguments, so a test can rebind
// the project between load and save and then call the real thing. The hook may
// run on another goroutine, so it reports failure by returning an error.
func withSaveStateInterposer(t *testing.T, interpose func(p *project, s State, save func(*project, State) error) error) {
	t.Helper()
	original := saveState
	saveState = func(p *project, s State) error {
		return interpose(p, s, original)
	}
	t.Cleanup(func() { saveState = original })
}

// windowsSharingViolation is the native Windows ERROR_SHARING_VIOLATION.
const windowsSharingViolation = syscall.Errno(32)

// rebindAttempt records the rename in the Git binding fixture.
type rebindAttempt struct {
	swaps int
	err   error
}

func (a *rebindAttempt) requirePerformed(t *testing.T, contract string, control func() error) {
	t.Helper()
	if a.swaps != 1 {
		t.Fatalf("%s: the save seam ran %d time(s), want 1", contract, a.swaps)
	}
	requireSwapSucceeded(t, contract, a.err, control)
}

type stateRebindAttempt struct {
	swaps int
	err   error
	move  stateFixtureSwap
}

func (a *stateRebindAttempt) perform(rebind func(*stateFixtureSwap) error) error {
	a.swaps++
	a.err = rebind(&a.move)
	return a.err
}

// interposeRebind installs a save seam that runs rebind once, after the load
// and before the real save.
func interposeRebind(t *testing.T, rebind func(*stateFixtureSwap) error) *stateRebindAttempt {
	t.Helper()
	attempt := &stateRebindAttempt{}
	withSaveStateInterposer(t, func(p *project, s State, save func(*project, State) error) error {
		if err := attempt.perform(rebind); err != nil {
			return err
		}
		return save(p, s)
	})
	return attempt
}

// interposeLaterRebind installs a confirmation seam that runs the real
// save-time confirmation and then rebind once: after the confirmation passed
// and before the publication. The save under test is the real one.
func interposeLaterRebind(t *testing.T, rebind func(*stateFixtureSwap) error) *stateRebindAttempt {
	t.Helper()
	attempt := &stateRebindAttempt{}
	original := confirmState
	confirmState = func(p *project) error {
		if err := original(p); err != nil {
			return err
		}
		return attempt.perform(rebind)
	}
	t.Cleanup(func() { confirmState = original })
	return attempt
}

// requirePerformed checks that the seam ran exactly once and verifies any
// refusal before the caller can take the movable-path assertions.
func (a *stateRebindAttempt) requirePerformed(t *testing.T, contract string, verifyRefusal func()) bool {
	t.Helper()
	if a.swaps != 1 {
		t.Fatalf("%s: the rebind seam ran %d time(s), want 1", contract, a.swaps)
	}
	a.move.requireSwapSucceeded(t, contract, a.err, verifyRefusal)
	return a.move.refusal == nil
}

// requireSwapSucceeded serves the init and Git policy fixtures.
func requireSwapSucceeded(t *testing.T, contract string, err error, control func() error) {
	t.Helper()
	if err == nil {
		return
	}
	if runtime.GOOS == "windows" && errors.Is(err, windowsSharingViolation) {
		if controlErr := control(); controlErr != nil {
			t.Fatalf("%s: control: the same swap failed again without a held handle: %v", contract, controlErr)
		}
		t.Skipf("%s: the rename was refused with a sharing violation while the project handle was held; the control without a handle succeeded", contract)
	}
	t.Fatalf("%s: rebind fixture failed: %v", contract, err)
}

// unconfirmedDiagnostic is the exact stderr of a save that refuses because the
// project state directory can no longer be confirmed, for the root the
// project was opened with.
func unconfirmedDiagnostic(root string) string {
	return "mandala: E_STATE_INVALID: project state directory " +
		strconv.Quote(filepath.Join(root, ".mandala")) +
		" can no longer be confirmed as the state directory read by this command; nothing was written\n"
}

// stateUnconfirmedDiagnostic is unconfirmedDiagnostic for a project that a
// command locates from root. It resolves root the way the command does, so it
// must be called before a rebind.
func stateUnconfirmedDiagnostic(t *testing.T, root string) string {
	t.Helper()
	published, err := canonicalDirectory(root)
	if err != nil {
		t.Fatalf("resolve %s: %v", root, err)
	}
	return unconfirmedDiagnostic(published)
}

// requireStateRefusal asserts the exact refusal contract: exit 2, empty stdout,
// and exactly the want diagnostic on stderr.
func requireStateRefusal(t *testing.T, contract string, code int, out, diagnostics, want string) {
	t.Helper()
	if code != 2 || out != "" || diagnostics != want {
		t.Errorf("%s: want the refusal exit 2, empty stdout and stderr %q; got exit %d, stdout %q, stderr %q", contract, want, code, out, diagnostics)
	}
}

// withStateOpenHook runs hook at the state.json data open in
// loadFromDirectory, after the lstat type check and before the open. The hook
// may run on another goroutine, so it reports failure by returning an error
// instead of calling t.Fatal.
func withStateOpenHook(t *testing.T, hook func(dir *os.Root) error) {
	t.Helper()
	original := openStateFile
	openStateFile = func(dir *os.Root) (*os.File, error) {
		if err := hook(dir); err != nil {
			return nil, err
		}
		return original(dir)
	}
	t.Cleanup(func() { openStateFile = original })
}

// runStateReproBounded runs a command with a deadline. A command that has not
// returned when the deadline passes fails the test naming the contract.
func runStateReproBounded(t *testing.T, contract string, command func() (int, string, string)) (int, string, string) {
	t.Helper()
	type outcome struct {
		code             int
		out, diagnostics string
	}
	done := make(chan outcome, 1)
	go func() {
		code, out, diagnostics := command()
		done <- outcome{code: code, out: out, diagnostics: diagnostics}
	}()
	select {
	case got := <-done:
		return got.code, got.out, got.diagnostics
	case <-time.After(stateReproLimit):
		t.Fatalf("%s: command did not return within %v", contract, stateReproLimit)
		return 0, "", ""
	}
}

// loadStateReproBounded runs Load with a deadline, for callers that must not
// block on the state entry.
func loadStateReproBounded(t *testing.T, contract, root string) (State, error) {
	t.Helper()
	type outcome struct {
		state State
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		state, err := Load(root)
		done <- outcome{state: state, err: err}
	}()
	select {
	case got := <-done:
		return got.state, got.err
	case <-time.After(stateReproLimit):
		t.Fatalf("%s: Load did not return within %v", contract, stateReproLimit)
		return State{}, nil
	}
}

// requireSymlinks skips the test when the platform cannot create symlinks.
func requireSymlinks(t *testing.T, dir string) {
	t.Helper()
	probe := filepath.Join(dir, "symlink-probe")
	if err := os.Symlink(dir, probe); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
}

// directoryIdentity captures a directory's identity for same-file checks.
func directoryIdentity(t *testing.T, dir string) os.FileInfo {
	t.Helper()
	info, err := readDirectoryIdentity(dir)
	if err != nil {
		t.Fatalf("capture identity of %s: %v", dir, err)
	}
	return info
}

func readDirectoryIdentity(dir string) (os.FileInfo, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	// File.Stat captures the file ID before the path can be rebound on Windows.
	info, statErr := f.Stat()
	return info, errors.Join(statErr, f.Close())
}

// requireSameDirectory fails the test when dir is no longer the directory
// captured in identity.
func requireSameDirectory(t *testing.T, contract, dir string, identity os.FileInfo) {
	t.Helper()
	if !os.SameFile(identity, directoryIdentity(t, dir)) {
		t.Errorf("%s: %s is not the directory established before Load", contract, dir)
	}
}

// newReproProject initializes a project with the goal and adds each cell
// through the real command, returning the project root.
func newReproProject(t *testing.T, root, goal string, cells ...string) string {
	t.Helper()
	// init only creates .mandala (init.go:37); the project directory itself
	// must exist.
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatalf("create %s: %v", root, err)
	}
	if code, _, diagnostics := runTestCommand(root, "init", goal); code != 0 {
		t.Fatalf("init %s: %s", root, diagnostics)
	}
	for _, cell := range cells {
		if code, _, diagnostics := runTestCommand(root, "add", cell); code != 0 {
			t.Fatalf("add %s in %s: %s", cell, root, diagnostics)
		}
	}
	return root
}

// appliedBatchState builds a project from the goal and cells, applies the
// batch document through the real command with no seams, and returns the
// state bytes the tool writes for it.
func appliedBatchState(t *testing.T, goal string, doc string, cells ...string) []byte {
	t.Helper()
	root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), goal, cells...)
	input := writeBatchFile(t, doc)
	code, out, diagnostics := runStateReproBounded(t, "control batch apply", func() (int, string, string) {
		return runBatchCommand(root, "", "--file", input)
	})
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("control batch apply: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
	return readBatchState(t, root)
}

// fixStateMtime pins a state file to a fixed timestamp, so a rewrite shows up
// as an mtime change even on coarse-mtime filesystems.
func fixStateMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("set mtime of %s: %v", path, err)
	}
}

// copyStateFile writes a copy of src at dst with mode 0600 and a fixed mtime.
func copyStateFile(t *testing.T, src, dst string, at time.Time) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatalf("create %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0600); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
	fixStateMtime(t, dst, at)
}
