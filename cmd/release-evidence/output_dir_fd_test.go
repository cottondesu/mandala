//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const outputDirDescriptorCountMarker = "release-evidence-output-dir-descriptor-count-helper"

// TestOutputDirDescriptorCount checks what every descriptor leak check in this
// package relies on: the platform reports how many descriptors the test
// process has open, and the number moves only when the test moves them. The
// Go runtime opens descriptors behind the first pipe and behind every child
// process; neither may look like a handle the code under test did not close.
func TestOutputDirDescriptorCount(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" || os.Args[3] != outputDirDescriptorCountMarker {
		// This control needs exact counts, so take them in a process with
		// no child descriptor still closing from an earlier test.
		exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirDescriptorCount$", outputDirDescriptorCountMarker, t.TempDir(), os.Environ())
		if exit != 0 {
			t.Fatalf("descriptor count control exited %d, stdout=%q stderr=%q", exit, stdout, stderr)
		}
		return
	}

	before := readOpenDescriptors(t)
	if before.err != nil {
		t.Fatalf("the platform must report the open descriptors of the test process: %v", before.err)
	}

	t.Run("pipe", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		open := readOpenDescriptors(t)
		if err := descriptorLeak(descriptorReading{count: before.count + 2}, open); err != nil {
			t.Fatalf("with both ends of a pipe open: %v", err)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		requireNoDescriptorLeak(t, before)
	})

	t.Run("child process", func(t *testing.T) {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		// The test binary itself, with no test to run: a child process that
		// depends on no program outside this repository.
		if out, err := exec.Command(self, "-test.run=^$").CombinedOutput(); err != nil {
			t.Fatalf("run a child process: %v (%s)", err, out)
		}
		requireNoDescriptorLeak(t, before)
	})
}

const (
	outputDirUnreadableDescriptorsMarker = "release-evidence-output-dir-unreadable-descriptors-helper"
	outputDirExactCountLeakMarker        = "release-evidence-output-dir-exact-count-leak-helper"
)

// TestOutputDirDescriptorLeakCheck is the control for the descriptor leak
// checks. It leaves a descriptor open on purpose and requires the check to
// report it with the numbers the platform reported, and it requires a check
// that could not read the descriptors to fail instead of passing.
func TestOutputDirDescriptorLeakCheck(t *testing.T) {
	if len(os.Args) == 5 && os.Args[2] == "--" && os.Args[3] == descriptorIdentityMarker {
		testDescriptorIdentityControl(t, os.Args[4])
		return
	}
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == outputDirExactCountLeakMarker {
		testExactCountLeakControl(t)
		return
	}
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == outputDirUnreadableDescriptorsMarker {
		// A platform that reports nothing: no directory lists descriptors.
		descriptorDirectories = []string{filepath.Join(t.TempDir(), "no-descriptors")}
		requireNoDescriptorLeak(t, descriptorReading{count: 1})
		return
	}

	t.Run("exact count leak and release", func(t *testing.T) {
		exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirDescriptorLeakCheck$", outputDirExactCountLeakMarker, t.TempDir(), os.Environ())
		if exit != 0 {
			t.Fatalf("exact-count leak control exited %d, stdout=%q stderr=%q", exit, stdout, stderr)
		}
	})

	t.Run("a reading the platform could not take", func(t *testing.T) {
		beforeErr := errors.New("open /dev/fd: operation not permitted")
		afterErr := errors.New("open /dev/fd: too many open files")
		cases := []struct {
			name          string
			before, after descriptorReading
			reason        error // the reading that could not be taken, the first one named
		}{
			{"before", descriptorReading{err: beforeErr}, descriptorReading{count: 4}, beforeErr},
			{"after", descriptorReading{count: 4}, descriptorReading{err: afterErr}, afterErr},
			{"both", descriptorReading{err: beforeErr}, descriptorReading{err: afterErr}, beforeErr},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := descriptorLeak(tc.before, tc.after)
				if want := "descriptor leak check NOT_RUN: " + tc.reason.Error(); err == nil || err.Error() != want || !errors.Is(err, tc.reason) {
					t.Fatalf("descriptorLeak(%+v, %+v) = %v, want %q wrapping the reason", tc.before, tc.after, err, want)
				}
			})
		}
	})

	t.Run("unreadable descriptors fail the check", func(t *testing.T) {
		// The child's output is reported only when this fails: a run that
		// passes must not print a NOT_RUN of its own.
		exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirDescriptorLeakCheck$", outputDirUnreadableDescriptorsMarker, t.TempDir(), os.Environ())
		const want = "descriptor leak check NOT_RUN: none of the descriptor directories could be read: "
		if exit != 1 || !strings.Contains(stdout, want) || !strings.Contains(stdout, "no such file or directory") {
			t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 1 and a failure naming the reason (%q…)", exit, stdout, stderr, want)
		}
	})

	t.Run("descriptor identities", testDescriptorIdentityControls)
}

func testExactCountLeakControl(t *testing.T) {
	t.Helper()
	before := readOpenDescriptors(t)
	if before.err != nil {
		t.Fatalf("the platform must report the open descriptors of the test process: %v", before.err)
	}
	leftOpen, err := os.Create(filepath.Join(t.TempDir(), "left-open"))
	if err != nil {
		t.Fatal(err)
	}
	open := readOpenDescriptors(t)
	want := fmt.Sprintf("%d descriptors were open before and %d are open now: a handle was not closed", before.count, before.count+1)
	if err := descriptorLeak(before, open); err == nil || err.Error() != want {
		t.Fatalf("leak check with a descriptor left open = %v, want %q", err, want)
	}
	if err := leftOpen.Close(); err != nil {
		t.Fatal(err)
	}
	if err := descriptorLeak(before, readOpenDescriptors(t)); err != nil {
		t.Fatalf("leak check after closing it: %v", err)
	}
}
