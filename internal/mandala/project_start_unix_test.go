//go:build linux || darwin

package mandala

// The working directory of the process is the one start whose identity is
// established before its first observation (see validatedProjectIdentity).
// These tests change the working directory of the process to a directory of a
// fixture and rely on t.Chdir to restore it.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRefusesWritableAncestor(t *testing.T) {
	parent := t.TempDir()
	root := newReproProject(t, filepath.Join(parent, "project"), "goal", "alpha")
	before := snapshotStateFile(t, batchStatePath(root))
	if err := os.Chmod(parent, 0777); err != nil {
		t.Fatal(err)
	}
	_, err := Load(root)
	if !isProblem(err, "E_STATE_INVALID") || !strings.Contains(err.Error(), "ancestor directory") {
		t.Fatalf("Load with a writable ancestor: %v, want an ancestor protection error", err)
	}
	before.requireUnchanged(t, "Load with a writable ancestor")
}

const handleStartContract = "the selection kept a handle open"

// misleadingObservation answers the observation of target with the identity
// of another directory; every other observation is the real one.
func misleadingObservation(t *testing.T, target string, other os.FileInfo) {
	t.Helper()
	real := observeDirectory
	observeDirectory = func(path string) (*directoryObservation, error) {
		observation, err := real(path)
		if err != nil || path != target {
			return observation, err
		}
		observation.close()
		return &directoryObservation{info: other}, nil
	}
	t.Cleanup(func() { observeDirectory = real })
}

// countStartOpens counts how often the selection opens target by name.
func countStartOpens(t *testing.T, target string) *int {
	t.Helper()
	real := openSelectionRoot
	opens := 0
	openSelectionRoot = func(parent *os.Root, name string) (*os.Root, error) {
		if parent == nil && name == target {
			opens++
		}
		return real(parent, name)
	}
	t.Cleanup(func() { openSelectionRoot = real })
	return &opens
}

// requireNearestProjectStatus requires the answer of a read of the project
// found from the working directory.
func requireNearestProjectStatus(t *testing.T, contract string, code int, out, diagnostics string) {
	t.Helper()
	if code != 0 && code != 1 {
		t.Errorf("%s: exit code %d, diagnostics %q", contract, code, diagnostics)
	}
	if !strings.Contains(out, `"goal A"`) || strings.Contains(out, "goal B") {
		t.Errorf("%s: the status names another project: %q", contract, out)
	}
	if strings.Contains(diagnostics, "mandala: E_") {
		t.Errorf("%s: unexpected diagnostic %q", contract, diagnostics)
	}
}

// startRefusalHandleCases adds the selection outcomes of a start whose first
// observation is not the directory validated before it.
// requireNothingOpened states that a start refused before its first open left
// no trace: no start directory was opened and no observation was handed out.
func requireNothingOpened(t *testing.T, contract string, opens *int, ledger *handleLedger) {
	t.Helper()
	if *opens != 0 || len(ledger.roots) != 0 || len(ledger.observations) != 0 {
		t.Errorf("%s: the start was opened before the refusal: opens %d, roots %d, observations %d", contract, *opens, len(ledger.roots), len(ledger.observations))
	}
}

func startRefusalHandleCases() []handleOutcomeCase {
	return []handleOutcomeCase{
		{
			name: "a start whose first observation is another directory is refused and the observation released",
			build: func(t *testing.T, f selectionFixture) handleCase {
				t.Chdir(f.project)
				canonical, err := canonicalDirectory(f.project)
				if err != nil {
					t.Fatal(err)
				}
				misleadingObservation(t, canonical, directoryIdentity(t, f.decoy))
				return handleCase{
					run: func() handleResult {
						var out, diagnostics bytes.Buffer
						code := runWithProjectStart([]string{"status", "--json"}, projectStart{path: f.project, processCWD: true}, strings.NewReader(""), &out, &diagnostics, "test")
						return handleResult{code: code, stdout: out.String(), diagnostics: diagnostics.String()}
					},
					verify:          handleRefusal(handleStartContract, 2, selectionDiagnostic),
					minObservations: 1,
				}
			},
		},
	}
}

// workingDirectoryStartRefusal refuses a start that names another directory
// than the working directory of the process and leaves no descriptor behind.
func workingDirectoryStartRefusal(t *testing.T, _ projectHandleDescriptorReading) {
	t.Helper()
	const contract = "a start that names the working directory while the process works elsewhere"
	f := newSelectionFixture(t)
	t.Chdir(f.base)
	// t.Chdir keeps the previous working directory open until the test ends,
	// so the reading that the refused start is compared with is taken after
	// the fixture and the change of directory, not before them.
	start := readProjectHandleDescriptors(t)
	if start.err != nil {
		t.Fatal(start.err)
	}
	code, out, diagnostics := runClaimingWorkingDirectory(f.project, "status", "--json")
	requireStateRefusal(t, contract, code, out, diagnostics, selectionDiagnostic)
	if err := projectHandleDescriptorLeak(start, readProjectHandleDescriptors(t)); err != nil {
		t.Fatal(err)
	}
}

// workingDirectorySearchOnlyAncestor repeats the refusal at a search-only
// ancestor for a start in the working directory of the process: the ancestor
// cannot be held and verified, so the project above it is not found.
func workingDirectorySearchOnlyAncestor(t *testing.T) {
	t.Helper()
	const contract = "discovery from the working directory did not refuse at a search-only ancestor"
	requireSearchOnly(t, t.TempDir())
	status, add := selectionOps[0], selectionOps[3]
	for _, below := range []bool{true, false} {
		name := "at the ancestor"
		if below {
			name = "below the ancestor"
		}
		t.Run(name, func(t *testing.T) {
			base := newReproProject(t, filepath.Join(t.TempDir(), "base"), "goal A", "alpha")
			before := snapshotStateFile(t, batchStatePath(base))
			locked := filepath.Join(base, "locked")
			from := locked
			if below {
				from = filepath.Join(locked, "start")
			}
			if err := os.MkdirAll(from, 0700); err != nil {
				t.Fatal(err)
			}
			requireSearchOnly(t, locked)
			want := searchOnlyOpenFailure(t, contract, locked)
			t.Chdir(from)
			for _, op := range []selectionOp{status, add} {
				code, out, diagnostics := runFromWorkingDirectory(op.command(t)...)
				requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
			}
			before.requireUnchanged(t, contract)
		})
	}
}

// workingDirectorySearchOnlyExactTarget repeats the refusal of an exact
// target that can only be searched for commands started in the working
// directory of the process.
func workingDirectorySearchOnlyExactTarget(t *testing.T) {
	t.Helper()
	const contract = "an exact target that can only be searched was not refused from the working directory"
	requireSearchOnly(t, t.TempDir())
	ops := []selectionOp{selectionOps[0], selectionOps[3], selectionOps[8]}
	runTarget := func(op selectionOp, target string) (int, string, string) {
		return runFromWorkingDirectory(append([]string{"--project", target}, op.command(t)...)...)
	}
	t.Run("ordinary absence", func(t *testing.T) {
		f := newSelectionFixture(t)
		locked := filepath.Join(f.base, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(f.base)
		for _, op := range ops {
			code, out, diagnostics := runTarget(op, "locked")
			requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
		}
		requireLoadRefused(t, contract, locked)
		unlockSearchOnly(t, locked)
		requireDirEntries(t, contract, locked, nil)
	})
	t.Run("invalid boundary / regular file", func(t *testing.T) {
		base := t.TempDir()
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(locked, ".mandala"), []byte("not a directory\n"), 0600); err != nil {
			t.Fatal(err)
		}
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(base)
		for _, op := range ops {
			code, out, diagnostics := runTarget(op, "locked")
			requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
		}
		requireLoadRefused(t, contract, locked)
	})
	t.Run("valid boundary", func(t *testing.T) {
		base := t.TempDir()
		locked, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "locked"), "goal A", "alpha"))
		if err != nil {
			t.Fatal(err)
		}
		before := snapshotStateFile(t, batchStatePath(locked))
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(base)
		for _, op := range ops {
			code, out, diagnostics := runTarget(op, filepath.Join(base, "locked"))
			requireStateRefusal(t, contract+"; "+op.name, code, out, diagnostics, want)
		}
		requireLoadRefused(t, contract, locked)
		before.requireUnchanged(t, contract)
		unlockSearchOnly(t, locked)
		requireOnlyStateFile(t, locked)
	})
	// clean names its exact invocation directory, so from the search-only
	// start itself the target is the start, held or refused.
	t.Run("implicit clean from the start without a boundary", func(t *testing.T) {
		base := t.TempDir()
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(locked)
		code, out, diagnostics := runFromWorkingDirectory("clean")
		requireStateRefusal(t, contract+"; clean", code, out, diagnostics, want)
		unlockSearchOnly(t, locked)
		requireDirEntries(t, contract, locked, nil)
	})
	t.Run("implicit clean from the start above an invalid boundary", func(t *testing.T) {
		base := t.TempDir()
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(locked, ".mandala"), []byte("not a directory\n"), 0600); err != nil {
			t.Fatal(err)
		}
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(locked)
		code, out, diagnostics := runFromWorkingDirectory("clean")
		requireStateRefusal(t, contract+"; clean", code, out, diagnostics, want)
		requireLoadRefused(t, contract, locked)
	})
	t.Run("implicit clean from the start above a valid boundary", func(t *testing.T) {
		base := t.TempDir()
		locked, err := canonicalDirectory(newReproProject(t, filepath.Join(base, "locked"), "goal A", "alpha"))
		if err != nil {
			t.Fatal(err)
		}
		before := snapshotStateFile(t, batchStatePath(locked))
		requireSearchOnly(t, locked)
		want := searchOnlyOpenFailure(t, contract, locked)
		t.Chdir(locked)
		code, out, diagnostics := runFromWorkingDirectory("clean")
		requireStateRefusal(t, contract+"; clean", code, out, diagnostics, want)
		requireLoadRefused(t, contract, locked)
		before.requireUnchanged(t, contract)
		unlockSearchOnly(t, locked)
		requireOnlyStateFile(t, locked)
	})
}

// TestCurrentDirectorySelectionRequiresWorkingDirectoryIdentity refuses a
// start that claims the working directory of the process without being it.
func TestCurrentDirectorySelectionRequiresWorkingDirectoryIdentity(t *testing.T) {
	const contract = "a start bound to the working directory requires the working directory to be that directory"
	f := newSelectionFixture(t)
	fresh := handleEmptyDirectory(t, f, "fresh")
	input := writeBatchFile(t, batchDocument(batchAdd("beta")))
	t.Chdir(f.base)
	before := snapshotStateFile(t, batchStatePath(f.project))
	decoy := snapshotStateFile(t, batchStatePath(f.decoy))
	cases := []struct {
		name   string
		target string
		run    func() (int, string, string)
	}{
		{"status from the named directory", f.project, func() (int, string, string) {
			return runClaimingWorkingDirectory(f.project, "status", "--json")
		}},
		{"status from a subdirectory", f.deep, func() (int, string, string) {
			return runClaimingWorkingDirectory(f.deep, "status", "--json")
		}},
		{"relative project from an unbound base", f.decoy, func() (int, string, string) {
			return runClaimingWorkingDirectory(f.decoy, "--project", ".", "status", "--json")
		}},

		{"clean", f.project, func() (int, string, string) {
			return runClaimingWorkingDirectory(f.project, "clean")
		}},
		{"batch apply", f.project, func() (int, string, string) {
			return runClaimingWorkingDirectory(f.project, "batch", "--file", input)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			canonical, cerr := canonicalDirectory(tc.target)
			if cerr != nil {
				t.Fatalf("%s; %s: canonical start: %v", contract, tc.name, cerr)
			}
			opens := countStartOpens(t, canonical)
			ledger := withHandleLedger(t)
			code, out, diagnostics := tc.run()
			requireStateRefusal(t, contract+"; "+tc.name, code, out, diagnostics, selectionDiagnostic)
			requireNothingOpened(t, contract+"; "+tc.name, opens, ledger)
			before.requireUnchanged(t, contract)
			decoy.requireUnchanged(t, contract)
			requireDirEntries(t, contract, fresh, nil)
		})
	}
	t.Run("init", func(t *testing.T) {
		canonical, cerr := canonicalDirectory(fresh)
		if cerr != nil {
			t.Fatalf("%s; init: canonical start: %v", contract, cerr)
		}
		opens := countStartOpens(t, canonical)
		ledger := withHandleLedger(t)
		var diagnostics bytes.Buffer
		_, code, err := initCommandAt(fresh, true, newInitState(t), &diagnostics)
		requireProblem(t, contract, err, "E_STATE_INVALID", "project directory changed while opening")
		requireNothingOpened(t, contract+"; init", opens, ledger)
		if code != 0 || diagnostics.Len() != 0 {
			t.Errorf("%s: init wrote before the refusal: code %d, %q", contract, code, diagnostics.String())
		}
		before.requireUnchanged(t, contract)
		decoy.requireUnchanged(t, contract)
		requireDirEntries(t, contract, fresh, nil)
	})
}

// TestFirstDirectoryObservationMatchesValidatedIdentity requires the first
// observation of a start to be the directory validated before it, for every
// way a command names its project, and keeps the stable answer otherwise.
func TestFirstDirectoryObservationMatchesValidatedIdentity(t *testing.T) {
	const contract = "the first observation of a start must be the directory validated before it"
	type variant struct {
		name string
		read bool
		plan func(f selectionFixture, fresh, input string) (working, target string, args []string)
	}
	variants := []variant{
		{"working directory", true, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.project, f.project, []string{"status", "--json"}
		}},
		{"working directory below the project", true, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.deep, f.deep, []string{"status", "--json"}
		}},
		{"relative --project", true, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.base, f.project, []string{"--project", "project", "status", "--json"}
		}},
		{"absolute --project", true, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.base, f.project, []string{"--project", f.project, "status", "--json"}
		}},
		{"clean", false, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.project, f.project, []string{"clean"}
		}},
		{"clean with --project", false, func(f selectionFixture, _, _ string) (string, string, []string) {
			return f.base, f.project, []string{"--project", "project", "clean"}
		}},
		{"batch apply", false, func(f selectionFixture, _, input string) (string, string, []string) {
			return f.project, f.project, []string{"batch", "--file", input}
		}},
		{"init", false, func(_ selectionFixture, fresh, _ string) (string, string, []string) {
			return fresh, fresh, []string{"init", "goal"}
		}},
		{"init with --project", false, func(f selectionFixture, fresh, _ string) (string, string, []string) {
			return f.base, fresh, []string{"--project", fresh, "init", "goal"}
		}},
	}
	for _, mode := range []string{"stable control", "misleading first observation"} {
		for _, v := range variants {
			t.Run(mode+"/"+v.name, func(t *testing.T) {
				f := newSelectionFixture(t)
				fresh := handleEmptyDirectory(t, f, "fresh")
				input := writeBatchFile(t, batchDocument(batchAdd("beta")))
				working, target, args := v.plan(f, fresh, input)
				t.Chdir(working)
				canonical, err := canonicalDirectory(target)
				if err != nil {
					t.Fatal(err)
				}
				misleading := mode != "stable control"
				if misleading {
					misleadingObservation(t, canonical, directoryIdentity(t, f.decoy))
				}
				opens := countStartOpens(t, canonical)
				before := snapshotStateFile(t, batchStatePath(f.project))
				decoy := snapshotStateFile(t, batchStatePath(f.decoy))
				var code int
				var out, diagnostics bytes.Buffer
				ledger := withHandleLedger(t)
				checkProjectHandlesReleased(t, ledger, func() {
					code = runWithProjectStart(args, projectStart{path: working, processCWD: true}, strings.NewReader(""), &out, &diagnostics, "test")
				})
				if !misleading {
					if strings.Contains(diagnostics.String(), "mandala: E_") {
						t.Errorf("%s: the stable start was refused: code %d, %q", contract, code, diagnostics.String())
					}
					if v.read {
						requireNearestProjectStatus(t, contract, code, out.String(), diagnostics.String())
					} else if code != 0 || out.Len() != 0 {
						t.Errorf("%s: code %d, stdout %q, diagnostics %q", contract, code, out.String(), diagnostics.String())
					}
					return
				}
				requireStateRefusal(t, contract, code, out.String(), diagnostics.String(), selectionDiagnostic)
				if *opens != 0 {
					t.Errorf("%s: the start directory was opened %d times before the refusal", contract, *opens)
				}
				if len(ledger.observations) < 1 {
					t.Errorf("%s: the refusal recorded no observation", contract)
				}
				before.requireUnchanged(t, contract)
				decoy.requireUnchanged(t, contract)
				requireDirEntries(t, contract, fresh, nil)
			})
		}
	}
}

// TestCurrentDirectorySelectionAcceptsStablePathAliases keeps the answer for
// a stable spelling of the working directory and for a named project.
func TestCurrentDirectorySelectionAcceptsStablePathAliases(t *testing.T) {
	const contract = "a stable spelling of the working directory selects the nearest project"
	t.Run("symbolic link in the working directory spelling", func(t *testing.T) {
		f := newSelectionFixture(t)
		link := filepath.Join(f.base, "link")
		if err := os.Symlink(f.deep, link); err != nil {
			t.Fatal(err)
		}
		t.Chdir(f.deep)
		t.Setenv("PWD", link)
		if got, err := os.Getwd(); err != nil || got != link {
			t.Fatalf("%s: working directory spelled %q, %v", contract, got, err)
		}
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		requireNearestProjectStatus(t, contract, code, out, diagnostics)
	})
	t.Run("clean removes the state of the project it starts in", func(t *testing.T) {
		f := newSelectionFixture(t)
		t.Chdir(f.project)
		code, out, diagnostics := runFromWorkingDirectory("clean")
		if code != 0 || out != "" || diagnostics != "" {
			t.Errorf("%s: code %d, stdout %q, diagnostics %q", contract, code, out, diagnostics)
		}
		requireEmptyBoundary(t, contract, f.project)
	})
	t.Run("clean from below keeps the state", func(t *testing.T) {
		f := newSelectionFixture(t)
		t.Chdir(f.deep)
		code, out, diagnostics := runFromWorkingDirectory("clean")
		if code != 0 || out != "" || diagnostics != "" {
			t.Errorf("%s: code %d, stdout %q, diagnostics %q", contract, code, out, diagnostics)
		}
		requireStateExists(t, f.project)
	})
	t.Run("init in a fresh directory", func(t *testing.T) {
		f := newSelectionFixture(t)
		fresh := handleEmptyDirectory(t, f, "fresh")
		t.Chdir(fresh)
		code, _, diagnostics := runFromWorkingDirectory("init", "goal")
		if code != 0 || strings.Contains(diagnostics, "mandala: E_") {
			t.Errorf("%s: code %d, diagnostics %q", contract, code, diagnostics)
		}
		requireStateExists(t, fresh)
	})
	t.Run("relative --project names another project", func(t *testing.T) {
		f := newSelectionFixture(t)
		t.Chdir(f.project)
		code, out, diagnostics := runFromWorkingDirectory("--project", "../decoy", "status", "--json")
		if code != 0 && code != 1 {
			t.Errorf("%s: code %d, diagnostics %q", contract, code, diagnostics)
		}
		if !strings.Contains(out, "goal B") {
			t.Errorf("%s: the status does not name the requested project: %q", contract, out)
		}
	})
}
