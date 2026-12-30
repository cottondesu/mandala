//go:build unix

package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// projectHandleDescriptorDirectories list the open descriptors of the test
// process on the Unix systems this package is tested on: Linux and the
// BSDs/macOS through devfs.
var projectHandleDescriptorDirectories = []string{"/proc/self/fd", "/dev/fd"}

// The Go runtime opens the descriptor of its I/O poller (kqueue on macOS,
// epoll on Linux) when it is first needed, not at process start; on macOS
// that is the first pipe or child process. A descriptor that appeared
// between a "before" and an "after" reading would be reported as a leak, so
// the test binary takes that first use here, before any test reads
// descriptors. A failure is reported by every reading instead.
var projectHandlePollerStartErr = startProjectHandlePoller()

func startProjectHandlePoller() error {
	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("start the Go runtime's poller: %w", err)
	}
	r.Close()
	w.Close()
	return nil
}

// readProjectHandleDescriptors reads the open descriptors of the test
// process: their numbers and, through each descriptor rather than through a
// name, what each is attached to. The listing itself is a descriptor and
// another one may still be closing, so readings are repeated until two in a
// row agree. Only the names are listed: os.ReadDir also lstats every entry,
// which macOS devfs refuses for some open descriptors (go.dev/issue/80143).
// The reading fails when no directory could be read, and the reason is
// logged: a check that could not run never passes.
func readProjectHandleDescriptors(t *testing.T) projectHandleDescriptorReading {
	t.Helper()
	if projectHandlePollerStartErr != nil {
		t.Log(projectHandlePollerStartErr)
		return projectHandleDescriptorReading{err: projectHandlePollerStartErr}
	}
	reading := readProjectHandleDescriptorsOnce()
	for try := 0; try < 20 && reading.err == nil; try++ {
		next := readProjectHandleDescriptorsOnce()
		same := next.err == nil && sameProjectHandleDescriptors(reading.identities, next.identities)
		reading = next
		if same {
			break
		}
	}
	if reading.err != nil {
		t.Log(reading.err)
	}
	return reading
}

func readProjectHandleDescriptorsOnce() projectHandleDescriptorReading {
	var reasons []string
	for _, dir := range projectHandleDescriptorDirectories {
		names, err := listProjectHandleDescriptorNames(dir)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		identities := make(map[int]projectHandleDescriptorIdentity, len(names))
		for _, name := range names {
			fd, err := strconv.Atoi(name)
			if err != nil {
				return projectHandleDescriptorReading{err: fmt.Errorf("read a descriptor number in %s: %w", dir, err)}
			}
			var stat syscall.Stat_t
			err = syscall.Fstat(fd, &stat)
			if errors.Is(err, syscall.EBADF) {
				// The listing itself is closed by now, and another descriptor
				// may have closed since its number was listed.
				continue
			}
			if err != nil {
				return projectHandleDescriptorReading{err: fmt.Errorf("fstat descriptor %d: %w", fd, err)}
			}
			identities[fd] = projectHandleDescriptorIdentity{
				device:   uint64(stat.Dev),
				inode:    uint64(stat.Ino),
				fileType: uint32(stat.Mode) & syscall.S_IFMT,
			}
		}
		if len(identities) == 0 {
			// At least the runtime poller is open.
			reasons = append(reasons, dir+" reported no open descriptors")
			continue
		}
		return projectHandleDescriptorReading{identities: identities}
	}
	return projectHandleDescriptorReading{err: fmt.Errorf("none of the descriptor directories could be read: %s", strings.Join(reasons, "; "))}
}

// listProjectHandleDescriptorNames closes the listing before returning.
func listProjectHandleDescriptorNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return names, err
}

func sameProjectHandleDescriptors(a, b map[int]projectHandleDescriptorIdentity) bool {
	if len(a) != len(b) {
		return false
	}
	for fd, identity := range a {
		if other, ok := b[fd]; !ok || other != identity {
			return false
		}
	}
	return true
}

// requireNoNewProjectHandleDescriptors fails when a descriptor is newly open
// since before, and when the descriptors cannot be read now: a check that
// could not run never passes.
func requireNoNewProjectHandleDescriptors(t *testing.T, before projectHandleDescriptorReading) {
	t.Helper()
	if err := projectHandleDescriptorLeak(before, readProjectHandleDescriptors(t)); err != nil {
		t.Fatal(err)
	}
}

const projectHandleDescriptorHelper = "mandala-project-handle-descriptor-helper"

// TestProjectHandleDescriptorCheck controls what the descriptor part of the
// handle check relies on: the platform reports the open descriptors of the
// test process; a descriptor the test leaves open is reported with its
// number; a number reused for another object does not hide it; a descriptor
// that closed meanwhile is not a leak; and a check that could not read the
// descriptors fails with NOT_RUN visible instead of passing.
func TestProjectHandleDescriptorCheck(t *testing.T) {
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == projectHandleDescriptorHelper {
		// A platform that reports nothing: no directory lists descriptors.
		projectHandleDescriptorDirectories = []string{filepath.Join(t.TempDir(), "no-descriptors")}
		requireNoNewProjectHandleDescriptors(t, readProjectHandleDescriptors(t))
		return
	}

	before := readProjectHandleDescriptors(t)
	if before.err != nil {
		t.Fatalf("descriptor leak check NOT_RUN: the platform must report the open descriptors of the test process: %v", before.err)
	}
	dir := t.TempDir()
	fixture := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	leaked := "is newly open: a handle was not closed"

	t.Run("a working directory start refused before the first open leaves no descriptor", func(t *testing.T) {
		workingDirectoryStartRefusal(t, before)
	})
	t.Run("a descriptor left open is reported, then cleared by closing", func(t *testing.T) {
		held, err := os.Open(fixture("held"))
		if err != nil {
			t.Fatal(err)
		}
		leak := projectHandleDescriptorLeak(before, readProjectHandleDescriptors(t))
		if want := fmt.Sprintf("descriptor %d (device ", held.Fd()); leak == nil || !strings.HasPrefix(leak.Error(), want) || !strings.HasSuffix(leak.Error(), leaked) {
			t.Fatalf("leak check with a descriptor left open = %v, want %q…%s", leak, want, leaked)
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if leak := projectHandleDescriptorLeak(before, readProjectHandleDescriptors(t)); leak != nil {
			t.Fatalf("leak check after closing it: %v", leak)
		}
	})

	t.Run("a reused descriptor number is still reported", func(t *testing.T) {
		first, err := os.Open(fixture("first"))
		if err != nil {
			t.Fatal(err)
		}
		number := first.Fd()
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		second, err := os.Open(fixture("second"))
		if err != nil {
			t.Fatal(err)
		}
		defer second.Close()
		if second.Fd() != number {
			t.Skipf("descriptor %d was not reused for the second file (got %d)", number, second.Fd())
		}
		leak := projectHandleDescriptorLeak(before, readProjectHandleDescriptors(t))
		if leak == nil || !strings.HasPrefix(leak.Error(), fmt.Sprintf("descriptor %d (", number)) || !strings.HasSuffix(leak.Error(), leaked) {
			t.Fatalf("leak check with a reused descriptor number = %v, want descriptor %d reported", leak, number)
		}
	})

	t.Run("a descriptor that closed meanwhile is not a leak", func(t *testing.T) {
		held, err := os.Open(fixture("transient"))
		if err != nil {
			t.Fatal(err)
		}
		with := readProjectHandleDescriptors(t)
		if _, ok := with.identities[int(held.Fd())]; !ok {
			t.Fatalf("the reading does not list the open descriptor %d", held.Fd())
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if leak := projectHandleDescriptorLeak(with, readProjectHandleDescriptors(t)); leak != nil {
			t.Fatalf("leak check after a descriptor closed: %v", leak)
		}
	})

	t.Run("a reading the platform could not take", func(t *testing.T) {
		reason := errors.New("open /dev/fd: operation not permitted")
		cases := []struct {
			name          string
			before, after projectHandleDescriptorReading
			when          string
		}{
			{"before", projectHandleDescriptorReading{err: reason}, before, "before"},
			{"after", before, projectHandleDescriptorReading{err: reason}, "after"},
			{"both", projectHandleDescriptorReading{err: reason}, projectHandleDescriptorReading{err: reason}, "before"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := projectHandleDescriptorLeak(tc.before, tc.after)
				if want := "descriptor leak check NOT_RUN: " + tc.when + " the command: " + reason.Error(); err == nil || err.Error() != want || !errors.Is(err, reason) {
					t.Fatalf("descriptorLeak = %v, want %q wrapping the reason", err, want)
				}
			})
		}
	})

	t.Run("unreadable descriptors fail the check", func(t *testing.T) {
		// The child's output is reported only when this fails: a run that
		// passes must not print a NOT_RUN of its own.
		exit, stdout, stderr := runProjectHandleHelper(t, "TestProjectHandleDescriptorCheck", projectHandleDescriptorHelper)
		const want = "descriptor leak check NOT_RUN: before the command: none of the descriptor directories could be read: "
		if exit != 1 || !strings.Contains(stdout, want) || !strings.Contains(stdout, "no such file or directory") {
			t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 1 and a failure naming the reason (%q…)", exit, stdout, stderr, want)
		}
	})
}
