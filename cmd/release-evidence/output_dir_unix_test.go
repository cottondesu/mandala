//go:build unix

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// descriptorDirectories list the open descriptors of the process on the Unix
// systems this package is tested on: Linux and the BSDs/macOS through devfs.
var descriptorDirectories = []string{"/proc/self/fd", "/dev/fd"}

// The Go runtime opens the descriptor of its I/O poller (kqueue on macOS,
// epoll on Linux) when it is first needed, not at process start; on macOS
// that is the first pipe or child process. A descriptor that appeared between
// a "before" and an "after" count would be reported as a leak, so the test
// binary takes that first use here, before any test counts descriptors. A
// failure is reported on every descriptor reading instead of stopping the
// test binary.
var pollerStartErr = startRuntimePoller()

func startRuntimePoller() error {
	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("start the Go runtime's poller: %w", err)
	}
	r.Close()
	w.Close()
	return nil
}

// descriptorReading is one reading of the open descriptors of the test
// process. A failed observation records the reason in err.
type descriptorReading struct {
	count      int
	identities map[int]descriptorIdentity
	err        error
}

// openDescriptorCount takes a baseline for the output-directory leak checks
// and reports whether it could be observed.
func openDescriptorCount(t *testing.T) (descriptorReading, bool) {
	t.Helper()
	reading := readOutputDirDescriptors(t)
	return reading, reading.err == nil
}

func readOutputDirDescriptors(t *testing.T) descriptorReading {
	t.Helper()
	if runtime.GOOS != "linux" {
		return readOpenDescriptors(t)
	}
	// A subprocess from an earlier test can still release its pidfd.
	identities, err := readDescriptorIdentities()
	if err != nil {
		t.Log(err)
	}
	return descriptorReading{identities: identities, err: err}
}

// readOpenDescriptors returns how many descriptors the test process has open.
// Reading the directory opens a descriptor of its own and a descriptor may
// still be closing, so readings are repeated until two in a row agree. Only
// the names are read: os.ReadDir also lstats every entry, which macOS devfs
// refuses for some open descriptors (go.dev/issue/80143).
func readOpenDescriptors(t *testing.T) descriptorReading {
	t.Helper()
	if pollerStartErr != nil {
		t.Log(pollerStartErr)
		return descriptorReading{err: pollerStartErr}
	}
	var reasons []string
	for _, dir := range descriptorDirectories {
		count, err := settledDescriptorCount(dir)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		return descriptorReading{count: count}
	}
	reading := descriptorReading{err: fmt.Errorf("none of the descriptor directories could be read: %s", strings.Join(reasons, "; "))}
	t.Log(reading.err)
	return reading
}

// settledDescriptorCount reads dir, which lists one entry per open
// descriptor, until two readings in a row agree.
func settledDescriptorCount(dir string) (int, error) {
	count, err := listedDescriptors(dir)
	if err != nil {
		return 0, err
	}
	settled := -1
	for try := 0; try < 20 && settled != count; try++ {
		settled = count
		count, err = listedDescriptors(dir)
		if err != nil {
			break
		}
	}
	return settled, err
}

func listedDescriptors(dir string) (int, error) {
	names, err := listDescriptorNames(dir)
	return len(names), err
}

// listDescriptorNames closes the listing before returning and avoids statting
// entries through macOS devfs.
func listDescriptorNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return names, nil
}

// descriptorLeak compares two readings of the open descriptors of the test
// process. When identities were recorded, only a newly open descriptor is
// reported as a leak. With count readings, the two counts must agree.
func descriptorLeak(before, after descriptorReading) error {
	switch {
	case before.err != nil:
		return fmt.Errorf("descriptor leak check NOT_RUN: %w", before.err)
	case after.err != nil:
		return fmt.Errorf("descriptor leak check NOT_RUN: %w", after.err)
	case before.identities != nil && after.identities != nil:
		return descriptorIdentityLeak(before.identities, after.identities)
	case before.count != after.count:
		return fmt.Errorf("%d descriptors were open before and %d are open now: a handle was not closed", before.count, after.count)
	}
	return nil
}

// assertNoDescriptorLeak reports NOT_RUN when either reading is unavailable.
func assertNoDescriptorLeak(t *testing.T, before descriptorReading, countable bool) {
	t.Helper()
	if !countable {
		t.Log("descriptor leak check NOT_RUN: the open descriptors could not be read before the operation")
		return
	}
	after := readOutputDirDescriptors(t)
	if after.err != nil {
		t.Log("descriptor leak check NOT_RUN: the open descriptors could not be read after the operation")
		return
	}
	if err := descriptorLeak(before, after); err != nil {
		t.Fatal(err)
	}
}

// requireNoDescriptorLeak fails when the number of open descriptors changed
// between before and now, and when the platform does not report them: a leak
// check that could not run never passes.
func requireNoDescriptorLeak(t *testing.T, before descriptorReading) {
	t.Helper()
	if err := descriptorLeak(before, readOpenDescriptors(t)); err != nil {
		t.Fatal(err)
	}
}

func chmodDir(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s %v: %v", path, mode, err)
	}
}

func TestOutputDirRejectsUntrustedParent(t *testing.T) {
	requireACLVerifier(t)
	base := reproResolvedTempDir(t)
	repo := reproDir(t, base, "source-root")
	cases := []struct {
		name string
		lay  func(t *testing.T) string // the output parent, built below base
	}{
		{"group-writable parent", func(t *testing.T) string {
			parent := reproDir(t, base, "group-writable")
			chmodDir(t, parent, 0o775)
			return parent
		}},
		{"other-writable parent", func(t *testing.T) string {
			parent := reproDir(t, base, "other-writable")
			chmodDir(t, parent, 0o777)
			return parent
		}},
		{"writable ancestor", func(t *testing.T) string {
			ancestor := reproDir(t, base, "untrusted-ancestor")
			chmodDir(t, ancestor, 0o777)
			return reproDir(t, ancestor, "parent") // itself 0755
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := tc.lay(t)
			out := filepath.Join(parent, "evidence")
			before := reproSnapshot(t, base)
			_, err := createOutputDir(out, repo)
			if err == nil {
				t.Fatalf("an output parent writable by others was accepted: %s", parent)
			}
			want := fmt.Sprintf("-output parent %s is not a trusted directory: ", parent)
			if !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("refusal text\n got: %s\nwant: %s…", err, want)
			}
			if !strings.Contains(err.Error(), "writable by group or others and not sticky") {
				t.Fatalf("the refusal does not name the broken rule: %s", err)
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the evidence directory exists after the refusal: %v", err)
			}
			reproAssertUntouched(t, base, before, "an untrusted output parent is refused before anything is created")
		})
	}
}

const outputDirUntrustedMarker = "release-evidence-output-dir-untrusted-parent-helper"

// TestOutputDirUntrustedParentCLI runs the real command once with -output
// below a directory writable by others and checks the refusal contract: exit
// status 1, the diagnostic on stderr, nothing on stdout, nothing created.
func TestOutputDirUntrustedParentCLI(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == outputDirUntrustedMarker {
		os.Args = append([]string{os.Args[0]}, os.Args[4:]...)
		main()
		return
	}
	requireACLVerifier(t)
	g := reproNewGit(t)
	base := reproResolvedTempDir(t)
	repo := reproSyntheticRepo(t, g)
	ancestor := reproDir(t, base, "untrusted-ancestor")
	chmodDir(t, ancestor, 0o777)
	parent := reproDir(t, ancestor, "parent")
	out := filepath.Join(parent, "evidence")
	before := reproSnapshot(t, base)
	exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirUntrustedParentCLI$", outputDirUntrustedMarker, repo,
		g.env(filepath.Dir(g.path)),
		"-output", out, "-candidate", strings.Repeat("a", 40), "-go", filepath.Join(base, "missing-go"), "-expected-go-minor", "1.27")
	reproWantRefusal(t, exit, stdout, stderr,
		fmt.Sprintf("release-evidence: -output parent %s is not a trusted directory: ", parent),
		"an untrusted output parent is refused with exit status 1")
	reproAssertUntouched(t, base, before, "an untrusted output parent is refused before anything is created")
}

func TestOutputDirAcceptsStickySystemDirectory(t *testing.T) {
	requireACLVerifier(t)
	base := reproResolvedTempDir(t)
	repo := reproDir(t, base, "source-root")
	sticky := reproDir(t, base, "sticky-system-directory")
	chmodDir(t, sticky, fs.ModeSticky|0o777) // writable by others, like /tmp

	out, err := establishOutputDir(filepath.Join(sticky, "evidence"), repo, outputSetupHooks{})
	if err != nil {
		t.Fatalf("a sticky directory owned by the effective user was refused: %v", err)
	}
	if !out.establishmentVerified {
		t.Error("the platform rule holds for every level, so the directory must be recorded as verified")
	}
	if got := out.childID.Mode().Perm(); got != evidenceDirPerm {
		t.Errorf("the evidence directory has mode %04o below a directory writable by others, want %04o", got, evidenceDirPerm)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Control: the same directory without the sticky bit is refused.
	plain := reproDir(t, base, "writable-control")
	chmodDir(t, plain, 0o777)
	_, err = establishOutputDir(filepath.Join(plain, "evidence"), repo, outputSetupHooks{})
	if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("-output parent %s is not a trusted directory: ", plain)) {
		t.Fatalf("a non-sticky directory writable by others was not refused: %v", err)
	}
}

// syntheticDirectory is an identity for the rule functions: a directory with
// the given permission bits owned by the given uid.
type syntheticDirectory struct {
	mode fs.FileMode
	uid  uint32
}

func (d syntheticDirectory) Name() string       { return "synthetic" }
func (d syntheticDirectory) Size() int64        { return 0 }
func (d syntheticDirectory) Mode() fs.FileMode  { return fs.ModeDir | d.mode }
func (d syntheticDirectory) ModTime() time.Time { return time.Unix(0, 0).UTC() }
func (d syntheticDirectory) IsDir() bool        { return true }
func (d syntheticDirectory) Sys() any           { return &syscall.Stat_t{Uid: d.uid} }

func TestOutputDirOwnerRule(t *testing.T) {
	euid := uint32(syscall.Geteuid())
	other := euid + 1 // never root or the effective user
	cases := []struct {
		name    string
		uid     uint32
		mode    fs.FileMode
		refused string // fragment of the refusal; empty when accepted
	}{
		{"owned by the effective user, private", euid, 0o700, ""},
		{"owned by the effective user, no group but other bits", euid, 0o707, "permissions for group or others are set"},
		{"owned by the effective user, group bits", euid, 0o750, "permissions for group or others are set"},
		{"owned by the effective user, group and other bits", euid, 0o770, "permissions for group or others are set"},
		{"owned by the effective user, conventional 0755", euid, 0o755, "permissions for group or others are set"},
		{"owned by another user, private", other, 0o700, "is not the effective user"},
	}
	if euid != 0 {
		// The child must be owned by the effective user: root ownership alone does not make it private.
		cases = append(cases, struct {
			name    string
			uid     uint32
			mode    fs.FileMode
			refused string
		}{"owned by root, private", 0, 0o700, "is not the effective user"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fi := syntheticDirectory{mode: tc.mode, uid: tc.uid}
			rule := childPrivate(euid, tc.uid, fs.ModeDir|tc.mode)
			err := checkOutputChild(fi)
			switch {
			case tc.refused == "":
				if rule != nil || err != nil {
					t.Fatalf("a private directory owned by the effective user was refused: rule %v, trust %v", rule, err)
				}
			case rule == nil || !strings.Contains(rule.Error(), tc.refused):
				t.Fatalf("rule result %q, want a refusal naming %q", rule, tc.refused)
			case err == nil || !strings.Contains(err.Error(), tc.refused):
				t.Fatalf("trust result %v, want a refusal naming %q", err, tc.refused)
			}
		})
	}

	t.Run("a directory the run did not make private is refused", func(t *testing.T) {
		requireACLVerifier(t)
		base := reproResolvedTempDir(t)
		repo := reproDir(t, base, "source-root")
		parent := reproDir(t, base, "parent")
		out := filepath.Join(parent, "evidence")
		var heldParent *os.Root
		_, err := establishOutputDir(out, repo, outputSetupHooks{afterMkdir: func(p *os.Root, base string) error {
			heldParent = p
			return os.Chmod(filepath.Join(parent, base), 0o750)
		}})
		want := fmt.Sprintf("-output %s could not be verified as a private directory created by this run: permissions for group or others are set (mode 0750); no evidence was written", out)
		if err == nil || err.Error() != want {
			t.Fatalf("refusal\n got: %v\nwant: %s", err, want)
		}
		if _, err := heldParent.Lstat("evidence"); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("the output parent is still open after the refusal: %v", err)
		}
		// Nothing is deleted by name: the directory stays, empty.
		entries, err := os.ReadDir(out)
		if err != nil || len(entries) != 0 {
			t.Fatalf("the refused evidence directory has %d entries (%v), want none", len(entries), err)
		}
	})
}

func TestOutputDirAncestorRule(t *testing.T) {
	euid := uint32(syscall.Geteuid())
	other := euid + 1
	cases := []struct {
		name    string
		uid     uint32
		mode    fs.FileMode
		refused string
	}{
		{"owned by root, conventional 0755", 0, 0o755, ""},
		{"owned by the effective user, 0755", euid, 0o755, ""},
		{"owned by the effective user, 0700", euid, 0o700, ""},
		{"owned by the effective user, writable by group", euid, 0o775, "writable by group or others and not sticky"},
		{"owned by the effective user, writable by others", euid, 0o777, "writable by group or others and not sticky"},
		{"owned by root, writable by others", 0, 0o777, "writable by group or others and not sticky"},
		{"owned by the effective user, sticky and writable by others", euid, fs.ModeSticky | 0o777, ""},
		{"owned by root, sticky and writable by others", 0, fs.ModeSticky | 0o777, ""},
	}
	if euid != 0 {
		cases = append(cases,
			struct {
				name    string
				uid     uint32
				mode    fs.FileMode
				refused string
			}{"owned by another user, 0755", other, 0o755, "neither root nor the effective user"},
			struct {
				name    string
				uid     uint32
				mode    fs.FileMode
				refused string
			}{"owned by another user, sticky and writable by others", other, fs.ModeSticky | 0o777, "neither root nor the effective user"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fi := syntheticDirectory{mode: tc.mode, uid: tc.uid}
			rule := ancestorTrusted(euid, tc.uid, fs.ModeDir|tc.mode)
			err := checkOutputAncestor(fi)
			switch {
			case tc.refused == "":
				if rule != nil || err != nil {
					t.Fatalf("a trusted directory was refused: rule %v, trust %v", rule, err)
				}
			case rule == nil || !strings.Contains(rule.Error(), tc.refused):
				t.Fatalf("rule result %q, want a refusal naming %q", rule, tc.refused)
			case err == nil || !strings.Contains(err.Error(), tc.refused):
				t.Fatalf("trust result %v, want a refusal naming %q", err, tc.refused)
			}
		})
	}

	t.Run("an identity without an owner is not trusted", func(t *testing.T) {
		err := checkOutputAncestor(syntheticNoOwner{})
		if err == nil || !strings.Contains(err.Error(), "owner is not reported by the file system") {
			t.Fatalf("trust result %v, want a refusal naming the missing owner", err)
		}
	})
}

type syntheticNoOwner struct{ syntheticDirectory }

func (d syntheticNoOwner) Sys() any { return nil }

func TestOutputDirVerifiedOnUnix(t *testing.T) {
	_, _, out := reproOutputDir(t)
	if !out.establishmentVerified {
		t.Error("the Unix rule was evaluated for every level and holds, so the directory must be recorded as verified")
	}
	if len(out.chain) == 0 {
		t.Error("no level of the output parent chain was recorded")
	}
	for n, level := range out.chain {
		uid, ok := fileOwnerUID(level)
		if !ok {
			t.Fatalf("level %d has no owner", n)
		}
		if err := ancestorTrusted(uint32(syscall.Geteuid()), uid, level.Mode()); err != nil {
			t.Fatalf("level %d of the chain does not pass the ancestor rule: %v", n, err)
		}
	}
}
