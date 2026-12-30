package mandala

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestInitNormalSuccessControl is the control of the init tests of design
// section 6.8: a normal init succeeds with exit 0 and empty stdout, and
// state.json holds the new state as contracted.
func TestInitNormalSuccessControl(t *testing.T) {
	const contract = "init control"
	root := t.TempDir()
	code, out, diagnostics := runTestCommand(root, "init", "init control")
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("init: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
	requireOnlyStateFile(t, root)

	want, err := NewState("init control")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	requireStateFileBytes(t, contract, batchStatePath(root), append(data, '\n'))

	loaded, err := Load(root)
	if err != nil || loaded.Goal != want.Goal || loaded.SchemaVersion != want.SchemaVersion || len(loaded.Cells) != 0 {
		t.Fatalf("load after init: %#v, err = %v", loaded, err)
	}
}

// Cover both directory lifecycles with the same publication method.
func testInitDoesNotReplaceStateAppearingBeforePublication(t *testing.T, hooks initHooks) {
	t.Helper()
	for _, reused := range []bool{false, true} {
		name := "fresh"
		if reused {
			name = "reused"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".mandala")
			if reused {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			hookCalls := 0
			hooks.afterMkdir = func(*os.Root) error {
				hookCalls++
				return nil
			}
			var snapshot stateFileSnapshot
			publishCalls := 0
			hooks.beforePublish = func(dir *os.Root) error {
				publishCalls++
				if err := dir.WriteFile("state.json", []byte("previous state\n"), 0600); err != nil {
					return err
				}
				snapshot = snapshotStateFile(t, filepath.Join(dir.Name(), "state.json"))
				return nil
			}

			err := initProject(root, newInitState(t), hooks)
			wantMkdirCalls := 1
			if reused {
				wantMkdirCalls = 0
			}
			if publishCalls != 1 || hookCalls != wantMkdirCalls {
				t.Fatalf("unexpected hook calls: afterMkdir=%d beforePublish=%d", hookCalls, publishCalls)
			}
			want := fmt.Sprintf("mandala: E_STATE_INVALID: state.json already exists in %q\n", filepath.Dir(snapshot.path))
			snapshot.requireUnchanged(t, name)
			requireInitDiagnostic(t, err, want)
			requireOnlyStateFile(t, root)
		})
	}
}

func TestInitDoesNotReplaceStateAppearingBeforePublication(t *testing.T) {
	testInitDoesNotReplaceStateAppearingBeforePublication(t, initHooks{
		rename: unsupportedInitRename,
	})
}

func TestInitPinsSelectedProjectDirectory(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	moved := filepath.Join(base, "moved")
	foreign := filepath.Join(base, "foreign")
	for _, path := range []string{root, filepath.Join(foreign, ".mandala")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	foreignState := batchStatePath(foreign)
	if err := os.WriteFile(foreignState, []byte("foreign state\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := snapshotStateFile(t, foreignState)
	var moveErr error
	calls := 0
	err := initProject(root, newInitState(t), initHooks{
		afterMkdir: func(proj *os.Root) error {
			calls++
			if info, err := proj.Lstat(".mandala"); err != nil || !info.IsDir() {
				t.Fatalf("afterMkdir did not receive the project root holding the new directory: %v", err)
			}
			moveErr = os.Rename(root, moved)
			if moveErr != nil {
				return moveErr
			}
			return os.Rename(foreign, root)
		},
	})
	if calls != 1 {
		t.Fatalf("afterMkdir ran %d times, want 1", calls)
	}
	requireSwapSucceeded(t, "init project rebind", moveErr, func() error { return os.Rename(root, moved) })
	if err != nil {
		t.Fatal(err)
	}
	f.path = batchStatePath(root)
	f.requireUnchanged(t, "foreign state after init")
	requireOnlyStateFile(t, root)
	requireOnlyStateFile(t, moved)
	loaded, err := Load(moved)
	if err != nil || loaded.Goal != newInitState(t).Goal {
		t.Fatalf("load pinned project: goal = %q, err = %v", loaded.Goal, err)
	}
}

// TestInitLinkFailureKeepsExistingStateAndRemovesTemp covers both publication
// orders. When the link is tried after an unsupported native rename, the
// unsupported result is reported ahead of the link failure.
func TestInitLinkFailureKeepsExistingStateAndRemovesTemp(t *testing.T) {
	for _, renameFirst := range []bool{false, true} {
		name := "link first"
		if renameFirst {
			name = "rename first"
		}
		t.Run(name, func(t *testing.T) {
			selectInitPublicationOrder(t, renameFirst)
			root := t.TempDir()
			renameCalls := 0
			err := initProject(root, newInitState(t), initHooks{
				link: func(*os.Root, string, string) error { return os.ErrPermission },
				rename: func(dir *os.Root, name string, temporary os.FileInfo) error {
					renameCalls++
					return unsupportedInitRename(dir, name, temporary)
				},
			})
			wantCause := os.ErrPermission.Error()
			wantCalls := 0
			if renameFirst {
				wantCause = fmt.Sprintf("%v; %v", errors.ErrUnsupported, os.ErrPermission)
				wantCalls = 1
			}
			requireInitDiagnostic(t, err, fmt.Sprintf("mandala: E_IO: cannot publish state.json without replacing: %s\n", wantCause))
			if renameCalls != wantCalls {
				t.Fatalf("rename attempts = %d, want %d", renameCalls, wantCalls)
			}
			requireNoInitPublication(t, root)
		})
	}
}

func TestInitUnexpectedPublicationErrorStops(t *testing.T) {
	root := t.TempDir()
	malformed := errors.New("unrecognized result")
	err := initProject(root, newInitState(t), initHooks{
		link: func(*os.Root, string, string) error {
			if preferInitRename {
				t.Fatal("link attempted after an unexpected native rename error")
			}
			return malformed
		},
		rename: func(*os.Root, string, os.FileInfo) error {
			if !preferInitRename {
				t.Fatal("rename attempted after an unexpected link error")
			}
			return malformed
		},
	})
	requireInitDiagnostic(t, err, "mandala: E_IO: cannot publish state.json without replacing: unrecognized result\n")
	requireNoInitPublication(t, root)
}

func TestInitUnsupportedPublicationReportsCauseWithoutNewState(t *testing.T) {
	root := t.TempDir()
	linkErr := fmt.Errorf("link unavailable: %w", errors.ErrUnsupported)
	renameErr := fmt.Errorf("rename unavailable: %w", errors.ErrUnsupported)
	err := initProject(root, newInitState(t), initHooks{
		link:   func(*os.Root, string, string) error { return linkErr },
		rename: func(*os.Root, string, os.FileInfo) error { return renameErr },
	})
	if !errors.Is(err, linkErr) || !errors.Is(err, renameErr) {
		t.Fatalf("publication did not report both causes: %v", err)
	}
	first, second := linkErr, renameErr
	if preferInitRename {
		first, second = second, first
	}
	requireInitDiagnostic(t, err, fmt.Sprintf("mandala: E_IO: cannot publish state.json without replacing: %v; %v\n", first, second))
	requireNoInitPublication(t, root)
}

// TestInitReportsCommittedStateWhenTempRemovalFails pins the diagnostic for a
// committed state whose temporary file could not be removed. The temp file is
// then a second hard link to state.json, and the safety design refuses a state
// file with more than one link as untrusted: another name could be used to
// change it. The committed state is read again once the leftover temporary
// name, documented as user-cleanable, is removed.
func TestInitReportsCommittedStateWhenTempRemovalFails(t *testing.T) {
	root := t.TempDir()
	var temp string
	err := initProject(root, newInitState(t), initHooks{
		rename: unsupportedInitRename,
		remove: func(dir *os.Root, name string) error {
			temp = filepath.Join(dir.Name(), name)
			return os.ErrPermission
		},
	})
	requireInitDiagnostic(t, err, fmt.Sprintf("mandala: E_IO: state was written but the temporary state file could not be removed: %v\n", os.ErrPermission))
	if temp == "" {
		t.Fatal("removal hook did not run")
	}
	if !os.SameFile(snapshotStateFile(t, temp).identity, snapshotStateFile(t, batchStatePath(root)).identity) {
		t.Fatal("committed state and leftover temp are different files")
	}
	if _, err := Load(root); !isProblem(err, "E_STATE_INVALID") {
		t.Fatalf("Load of a state with a second hard link: err = %v, want E_STATE_INVALID", err)
	}
	if err := os.Remove(temp); err != nil {
		t.Fatalf("remove the leftover temporary state: %v", err)
	}
	loaded, err := Load(root)
	if err != nil || loaded.Goal != newInitState(t).Goal {
		t.Fatalf("committed state: goal = %q, err = %v", loaded.Goal, err)
	}
}

func unsupportedInitRename(*os.Root, string, os.FileInfo) error {
	return errors.ErrUnsupported
}

func newInitState(t *testing.T) State {
	t.Helper()
	state, err := NewState("init fixture")
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func requireInitDiagnostic(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("init succeeded, want diagnostic %q", want)
	}
	var stderr bytes.Buffer
	if code := writeError(&stderr, err); code != 2 || stderr.String() != want {
		t.Fatalf("init: exit = %d, stderr = %q, want exit 2 and stderr %q", code, stderr.String(), want)
	}
}

func requireNoInitPublication(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".mandala"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("init left directory entries %v, err = %v", entries, err)
	}
}

// TestInitRefusesStateDirectoryAppearingDuringInitialization pins the
// contention outcome of init: when ".mandala" appears below the selected
// project after the observation that scheduled its creation, init neither
// attaches to that directory nor publishes state into it. The command exits 2
// with empty stdout and the fixed E_STATE_INVALID message, the competing entry
// is left as it was found, and the ignore rule written by the Git phase that
// already completed stays in place.
func TestInitRefusesStateDirectoryAppearingDuringInitialization(t *testing.T) {
	requireGit(t)
	const contract = "init attached to a state directory it did not create"
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, dir string)
		entries []string
	}{
		{name: "holding a foreign state", prepare: writeContendedState, entries: []string{"state.json"}},
		{name: "empty", prepare: func(*testing.T, string) {}, entries: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initFixtureRepository(t, nil)
			before := readFixtureExclude(t, root)
			dir := filepath.Join(root, ".mandala")
			var contended *stateFileSnapshot
			fired := false
			original := gitExcludeAfterProbe
			gitExcludeAfterProbe = func() {
				fired = true
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Errorf("%s: create the contending directory: %v", contract, err)
					return
				}
				test.prepare(t, dir)
				if test.entries != nil {
					snapshot := snapshotStateFile(t, filepath.Join(dir, "state.json"))
					contended = &snapshot
				}
			}
			t.Cleanup(func() { gitExcludeAfterProbe = original })

			code, out, diagnostics := runTestCommand(root, "init", "contended goal")
			if !fired {
				t.Fatalf("%s: init did not complete its Git phase: exit %d, stderr %q", contract, code, diagnostics)
			}
			requireStateRefusal(t, contract, code, out, diagnostics,
				"mandala: E_STATE_INVALID: project state directory appeared during initialization\n")
			requireDirEntries(t, contract, dir, test.entries)
			requireNoStateTempFiles(t, contract, dir)
			if contended != nil {
				contended.requireUnchanged(t, contract)
			}
			// The Git phase had completed: its ignore rule stays.
			rule := []byte(gitExcludeRule + "\n")
			content, err := os.ReadFile(fixtureExcludePath(t, root))
			switch {
			case err == nil && !before.present && bytes.Equal(content, rule),
				err == nil && before.present && bytes.HasPrefix(content, before.content) && bytes.HasSuffix(content, rule):
			default:
				t.Errorf("%s: ignore rule of the completed Git phase = %q, err = %v; before: present=%t content=%q",
					contract, content, err, before.present, before.content)
			}
		})
	}
}

// writeContendedState gives the contending directory a state file with known
// content, so that a publication into it would be visible as an exact byte
// difference.
func writeContendedState(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("{\"contending\":\"writer\"}\n"), 0600); err != nil {
		t.Fatalf("%s: write the contending state %s: %v", "init contention", path, err)
	}
	fixStateMtime(t, path, rebindFixed)
}
