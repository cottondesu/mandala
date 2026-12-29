package mandala

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The tests in this file pin owner Decision 5 (v0.5.2 R4) for the notice a
// successful init prints in a Git layout it cannot verify: the notice is
// best-effort once the state is published (N-03), it is one line per
// successful init and nothing suppresses a later one (N-04), and a normal
// Git layout keeps its silent contract. Every fixture is synthetic and
// lives in t.TempDir(); nothing here uses the network.

// noticeWriter stands in for a standard stream and records every write a
// command attempts. It reports err, or a short write when short is set.
type noticeWriter struct {
	short  bool
	err    error
	writes []string
}

func (w *noticeWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, string(p))
	if w.short {
		return len(p) - 1, nil
	}
	return 0, w.err
}

// runWithBuffers runs one command in start with a buffer on each standard
// stream.
func runWithBuffers(t *testing.T, what, start string, args ...string) commandOutcome {
	t.Helper()
	return withinGitBindingTimeout(t, what, func() commandOutcome {
		var stdout, diagnostics bytes.Buffer
		code := Run(args, start, &stdout, &diagnostics)
		return commandOutcome{code: code, stdout: stdout.String(), diagnostics: diagnostics.String()}
	})
}

// directoryEntries lists the names in root, one per line and sorted, so
// that "nothing else was recorded" is a precise statement.
func directoryEntries(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// withEntry returns the listing of names with one more name in it.
func withEntry(names, name string) string {
	list := []string{name}
	if names != "" {
		list = append(strings.Split(names, "\n"), name)
	}
	sort.Strings(list)
	return strings.Join(list, "\n")
}

// TestInitNoticeWriteFailureKeepsPublishedState pins N-03: the notice of a
// successful init is best-effort. When stderr cannot be written, the exit
// code stays 0, stdout stays empty, exactly one line was attempted, the
// published state is complete and the project is ordinary afterwards, and
// the Git metadata that could not be verified is untouched.
func TestInitNoticeWriteFailureKeepsPublishedState(t *testing.T) {
	requireGit(t)
	layouts := []unverifiedLayoutCase{
		{name: "linked worktree", build: linkedWorktreeLayout()},
		{name: "separate Git directory", build: separateGitDirectoryLayout()},
		{name: "gitdir file", build: gitdirFileLayout(writeVictimExclude, false)},
	}
	writers := []struct {
		name  string
		build func() *noticeWriter
	}{
		{name: "write error", build: func() *noticeWriter {
			return &noticeWriter{err: errors.New("stderr unavailable")}
		}},
		{name: "short write", build: func() *noticeWriter {
			return &noticeWriter{short: true}
		}},
	}
	for _, layout := range layouts {
		for _, writer := range writers {
			t.Run(layout.name+"/"+writer.name, func(t *testing.T) {
				selectGitExcludeLayoutVariant(t, gitExcludeLayoutOmit)
				built := layout.build(t)
				before := snapshotForeignRepository(t, built.gitDir)
				t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })
				want := expectedOmissionNotice(reportedCommonDirectory(t, built.project)) + "\n"
				stderr := writer.build()

				var stdout bytes.Buffer
				outcome := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
					code := Run([]string{"init", "goal"}, built.project, &stdout, stderr)
					return commandOutcome{code: code, stdout: stdout.String()}
				})

				if outcome.code != 0 || outcome.stdout != "" {
					t.Fatalf("%s, %s: init with a failing stderr: exit=%d stdout=%q, want exit 0 and empty stdout",
						layout.name, writer.name, outcome.code, outcome.stdout)
				}
				if len(stderr.writes) != 1 || stderr.writes[0] != want || strings.Count(want, "\n") != 1 {
					t.Errorf("%s, %s: init attempted %d write(s) to stderr (%q), want exactly one line %q",
						layout.name, writer.name, len(stderr.writes), stderr.writes, want)
				}

				// The published state is complete.
				loaded, err := Load(built.project)
				if err != nil || loaded.Goal != "goal" {
					t.Errorf("%s, %s: the state must be published and loadable, got goal %q and %v",
						layout.name, writer.name, loaded.Goal, err)
				}
				// The project is an ordinary project afterwards: a second
				// init is the known refusal and prints no notice.
				second := runWithBuffers(t, "mandala init", built.project, "init", "goal")
				if second.code != 2 || second.stdout != "" ||
					!strings.Contains(second.diagnostics, "state.json already exists") ||
					strings.Contains(second.diagnostics, "mandala: note:") {
					t.Errorf("%s, %s: a second init must report the existing state without a notice, got exit=%d stdout=%q stderr=%q",
						layout.name, writer.name, second.code, second.stdout, second.diagnostics)
				}
				assertForeignRepositoryUntouched(t, before)
			})
		}
	}
}

// TestInitNoticeRepeatsAfterClean pins N-04: one line per successful init
// and no persistent state. After clean, which keeps the empty .mandala
// boundary, init prints the same notice again, byte for byte, and the project
// holds nothing but the state directory for as long as the notice applies.
func TestInitNoticeRepeatsAfterClean(t *testing.T) {
	requireGit(t)
	layouts := []unverifiedLayoutCase{
		{name: "linked worktree", build: linkedWorktreeLayout()},
		{name: "separate Git directory", build: separateGitDirectoryLayout()},
	}
	for _, layout := range layouts {
		t.Run(layout.name, func(t *testing.T) {
			selectGitExcludeLayoutVariant(t, gitExcludeLayoutOmit)
			built := layout.build(t)
			before := snapshotForeignRepository(t, built.gitDir)
			t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })
			empty := directoryEntries(t, built.project)

			first := runWithBuffers(t, "mandala init", built.project, "init", "goal")
			want := expectedOmissionNotice(reportedCommonDirectory(t, built.project)) + "\n"
			if first.code != 0 || first.stdout != "" || first.diagnostics != want {
				t.Fatalf("%s: first init: exit=%d stdout=%q stderr=%q, want exit 0, empty stdout and %q",
					layout.name, first.code, first.stdout, first.diagnostics, want)
			}
			if strings.Count(want, "\n") != 1 {
				t.Errorf("%s: the notice must be exactly one line, got %q", layout.name, want)
			}
			// Nothing was recorded besides the state: one new entry in the
			// project, and it holds the state file only.
			if entries := directoryEntries(t, built.project); entries != withEntry(empty, ".mandala") {
				t.Errorf("%s: init recorded more than the state directory: the project holds %q, want %q",
					layout.name, entries, withEntry(empty, ".mandala"))
			}
			if inner := directoryEntries(t, filepath.Join(built.project, ".mandala")); inner != "state.json" {
				t.Errorf("%s: .mandala holds %q, want state.json only", layout.name, inner)
			}

			cleaned := runWithBuffers(t, "mandala clean", built.project, "clean")
			if cleaned.code != 0 || cleaned.stdout != "" || cleaned.diagnostics != "" {
				t.Fatalf("%s: clean: exit=%d stdout=%q stderr=%q, want exit 0 and no output",
					layout.name, cleaned.code, cleaned.stdout, cleaned.diagnostics)
			}
			// clean removes the state file only; the empty .mandala boundary
			// stays in place (OD-1), so the project holds nothing else.
			if after := directoryEntries(t, built.project); after != withEntry(empty, ".mandala") {
				t.Fatalf("%s: clean left %q, want %q", layout.name, after, withEntry(empty, ".mandala"))
			}
			if inner := directoryEntries(t, filepath.Join(built.project, ".mandala")); inner != "" {
				t.Errorf("%s: .mandala holds %q after clean, want nothing", layout.name, inner)
			}

			second := runWithBuffers(t, "mandala init", built.project, "init", "goal")
			if second.code != 0 || second.stdout != "" || second.diagnostics != first.diagnostics {
				t.Errorf("%s: init after clean: exit=%d stdout=%q stderr=%q, want exit 0, empty stdout and the same notice %q",
					layout.name, second.code, second.stdout, second.diagnostics, first.diagnostics)
			}
			assertForeignRepositoryUntouched(t, before)
		})
	}
}

// TestInitNormalLayoutWritesNothingToStderr pins the other half of the
// contract: in a layout init can verify, nothing is written to stderr at
// all, so a failing stderr changes nothing; stdout stays empty, the exit
// code stays 0 and the rule lands in the repository's exclude file.
func TestInitNormalLayoutWritesNothingToStderr(t *testing.T) {
	requireGit(t)
	root := initFixtureRepository(t, nil)
	exclude := readFixtureExclude(t, root)
	stderr := &noticeWriter{err: errors.New("stderr unavailable")}

	var stdout bytes.Buffer
	code := withinGitBindingTimeout(t, "mandala init", func() int {
		return Run([]string{"init", "goal"}, root, &stdout, stderr)
	})

	if code != 0 || stdout.String() != "" {
		t.Fatalf("init in a normal layout with a failing stderr: exit=%d stdout=%q, want exit 0 and empty stdout",
			code, stdout.String())
	}
	if len(stderr.writes) != 0 {
		t.Errorf("init in a normal layout wrote to stderr: %q", stderr.writes)
	}
	requireExcludeRuleAppended(t, root, exclude)
}

// TestInitNoticeBestEffortDoesNotCoverResultOutput draws the line of
// Decision 5: only the notice of a successful init is best-effort. A
// command whose result cannot be written to stdout still reports E_IO with
// exit 2.
func TestInitNoticeBestEffortDoesNotCoverResultOutput(t *testing.T) {
	requireGit(t)
	layout := linkedWorktreeLayout()(t)
	before := snapshotForeignRepository(t, layout.gitDir)
	t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })

	initialized := runWithBuffers(t, "mandala init", layout.project, "init", "goal")
	if initialized.code != 0 || initialized.stdout != "" || initialized.diagnostics == "" {
		t.Fatalf("init in a linked worktree: exit=%d stdout=%q stderr=%q, want exit 0, empty stdout and one notice",
			initialized.code, initialized.stdout, initialized.diagnostics)
	}

	stdout := &noticeWriter{err: errors.New("stdout unavailable")}
	var diagnostics bytes.Buffer
	code := withinGitBindingTimeout(t, "mandala status", func() int {
		return Run([]string{"status"}, layout.project, stdout, &diagnostics)
	})
	if code != 2 || !strings.Contains(diagnostics.String(), "mandala: E_IO: write stdout: stdout unavailable") {
		t.Errorf("status with a failing stdout: exit=%d stderr=%q, want exit 2 and an E_IO write failure",
			code, diagnostics.String())
	}
	if len(stdout.writes) == 0 {
		t.Errorf("status did not attempt to write its result")
	}
}
