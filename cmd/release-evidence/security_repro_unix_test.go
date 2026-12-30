//go:build unix

package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Unix-only tests from the security review of the release-evidence collector
// (see security_repro_test.go).

const (
	reproPermissionsMarker = "release-evidence-security-repro-permissions-helper"
	reproStatusMarker      = "release-evidence-security-repro-status-helper"
)

// TestSecurityReproEvidencePermissions is the reproduction for finding E
// (CWE-276). With the usual umask 022, the evidence directory and every file
// in it must be readable by the releasing account only: the directory 0700 and
// the files 0600. They list the modified and untracked file names of the
// checkout. The umask is set in a child process only. The child collects a
// complete evidence set through the real constructor, reports the modes it
// observes through the retained directory handle, and this test asserts them.
func TestSecurityReproEvidencePermissions(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == reproPermissionsMarker {
		reproPermissionsChild(t, os.Args[4])
		return
	}
	requireACLVerifier(t)

	base := reproResolvedTempDir(t)
	exit, stdout, stderr := reproRunHelper(t, "^TestSecurityReproEvidencePermissions$", reproPermissionsMarker,
		base, os.Environ(), filepath.Join(base, "child"))
	const contract = "release-evidence safety contract violated (finding E, CWE-276): " +
		"with umask 022 the evidence must be readable by the releasing account only"
	if exit != 0 {
		t.Fatalf("the child process that collected the evidence exited %d\nstdout=%q\nstderr=%q", exit, stdout, stderr)
	}
	if stderr != "" {
		t.Errorf("%s: the child process wrote to stderr: %q", contract, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	// A passing test binary ends its output with "PASS".
	if n := len(lines); n > 0 && lines[n-1] == "PASS" {
		lines = lines[:n-1]
	}
	if len(lines) == 0 || lines[0] != "dir mode=0700" {
		t.Errorf("%s: the evidence directory is reported as %q, want \"dir mode=0700\"", contract, firstLine([]byte(strings.Join(lines, "\n"))))
		return
	}
	seen := map[string]string{}
	for _, line := range lines[1:] {
		rest, ok := strings.CutPrefix(line, "entry mode=")
		if !ok {
			t.Errorf("%s: unexpected line from the child process: %q", contract, line)
			continue
		}
		mode, rest, _ := strings.Cut(rest, " type=")
		kind, name, _ := strings.Cut(rest, " name=")
		seen[name] = mode + " " + kind
		if mode != "0600" || kind != "f" {
			t.Errorf("%s: %s is a regular file with mode %s, want a regular file with mode 0600", contract, name, mode)
		}
	}
	if len(seen) != 26 { // 12 records with .stdout and .stderr, manifest.json, summary.md
		t.Errorf("%s: %d entries in the evidence directory, want 26: %q", contract, len(seen), seen)
	}
	// The checks above must have seen a complete collection.
	for _, name := range []string{"manifest.json", "summary.md", "01-go-test-count1.stdout", "12-final-status.stderr"} {
		if _, ok := seen[name]; !ok {
			t.Errorf("%s: %s is missing after a complete collection", contract, name)
		}
	}
}

// reproPermissionsChild runs in the child process of
// TestSecurityReproEvidencePermissions. All directories are created below
// work, which belongs to the parent test and is removed by it.
func reproPermissionsChild(t *testing.T, work string) {
	t.Helper()
	requireACLVerifier(t)
	// The umask of this child process only; the parent process is untouched.
	syscall.Umask(0o022)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	root := reproDir(t, work, "source-root")
	parent := reproDir(t, work, "parent")
	out, err := createOutputDir(filepath.Join(parent, "evidence"), root)
	if err != nil {
		t.Fatalf("createOutputDir: %v", err)
	}
	defer out.Close()
	c := reproCollector(out, root, &scriptedRunner{script: baseScript()})
	if err := reproCollect(t, c); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	// Modes are read through the retained directory handle, not by name.
	info, err := out.child.Lstat(".")
	if err != nil {
		t.Fatalf("lstat the evidence directory: %v", err)
	}
	fmt.Printf("dir mode=%04o\n", info.Mode().Perm())
	f, err := out.child.Open(".")
	if err != nil {
		t.Fatalf("open the evidence directory: %v", err)
	}
	entries, err := f.ReadDir(-1)
	closeErr := f.Close()
	if err != nil {
		t.Fatalf("read the evidence directory: %v", err)
	}
	if closeErr != nil {
		t.Fatalf("close the evidence directory: %v", closeErr)
	}
	for _, e := range entries {
		info, err := out.child.Lstat(e.Name())
		if err != nil {
			t.Fatalf("lstat %s: %v", e.Name(), err)
		}
		kind := "other"
		switch {
		case info.Mode().IsRegular():
			kind = "f"
		case info.IsDir():
			kind = "d"
		case info.Mode()&fs.ModeSymlink != 0:
			kind = "l"
		}
		fmt.Printf("entry mode=%04o type=%s name=%s\n", info.Mode().Perm(), kind, e.Name())
	}
}

// reproFakeGit stands in for a local account that can replace entries in the
// output parent. Once the output directory exists, the first git call of the
// collector moves it away and puts something else at its path. The real git
// then answers the call.
const reproFakeGit = `#!/bin/sh
if [ -d "$REPRO_OUT" ] && [ ! -e "$REPRO_MOVED" ]; then
	"$REPRO_MV" "$REPRO_OUT" "$REPRO_MOVED" || exit 1
	case "$REPRO_SWAP" in
	symlink) "$REPRO_LN" -s "$REPRO_DECOY" "$REPRO_OUT" ;;
	directory) "$REPRO_MV" "$REPRO_ATTACKER" "$REPRO_OUT" ;;
	esac
fi
exec "$REPRO_REAL_GIT" "$@"
`

// reproCLISwap is the end-to-end scenario: the real CLI, the real
// createOutputDir and the real runner, in a synthetic git repository, with a
// fake git first on PATH that replaces the output directory during the
// collection.
type reproCLISwap struct {
	base    string
	repo    string
	outPath string // the published -output path
	moved   string // where the directory this run wrote to is after the swap
	decoy   string // where the decoy is before the swap
	after   string // where the decoy is after the swap
	env     []string
}

// reproCLIRun runs the CLI in a child process through the helper entry of the
// named test. The go tool is missing, so no gate command runs and the
// collection holds the 8 captures of the four git queries, manifest.json and
// summary.md.
func (sc reproCLISwap) run(t *testing.T, test, marker string) (exit int, stdout, stderr string) {
	t.Helper()
	return reproRunHelper(t, test, marker, sc.repo, sc.env,
		"-output", sc.outPath, "-candidate", strings.Repeat("a", 40),
		"-go", filepath.Join(sc.base, "missing-go"), "-expected-go-minor", "1.27")
}

// reproNewCLISwap builds the scenario with the given swap ("symlink" or
// "directory"). It skips when /bin/sh, mv or ln is not available: the fake
// git cannot be built then.
func reproNewCLISwap(t *testing.T, swap string) reproCLISwap {
	t.Helper()
	requireACLVerifier(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("/bin/sh is not available: %v", err)
	}
	g := reproNewGit(t)
	repo := reproSyntheticRepo(t, g)
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Skipf("mv is not available: %v", err)
	}
	ln, err := exec.LookPath("ln")
	if err != nil {
		t.Skipf("ln is not available: %v", err)
	}
	base := reproResolvedTempDir(t)
	// A parent that other local accounts can replace entries in.
	parent := reproDir(t, base, "parent")
	outPath := filepath.Join(parent, "evidence")
	decoy := reproDir(t, base, "decoy")
	reproSentinelFile(t, decoy)
	attacker := reproDir(t, base, "attacker-out")
	reproSentinelFile(t, attacker)
	// The fake git runs with a PATH that holds nothing but itself.
	script := filepath.Join(reproDir(t, base, "bin"), "git")
	if err := os.WriteFile(script, []byte(reproFakeGit), 0o755); err != nil {
		t.Fatal(err)
	}
	after := decoy
	if swap == "directory" {
		after = outPath
	}
	return reproCLISwap{
		base:    base,
		repo:    repo,
		outPath: outPath,
		moved:   filepath.Join(base, "evidence-moved"),
		decoy:   decoy,
		after:   after,
		env: g.env(filepath.Dir(script),
			"REPRO_OUT="+outPath, "REPRO_MOVED="+filepath.Join(base, "evidence-moved"), "REPRO_SWAP="+swap,
			"REPRO_DECOY="+decoy, "REPRO_ATTACKER="+attacker, "REPRO_REAL_GIT="+g.path,
			"REPRO_MV="+mv, "REPRO_LN="+ln),
	}
}

// reproAssertCLILatched asserts the CLI contract of a latched binding: exit
// code 1, nothing on stderr, a stdout that holds the BLOCKED status line for
// the published path and only `blocked:` reason lines, exactly one of them the
// reason for the lost binding, and the run's complete evidence in the
// directory this run wrote to.
func reproAssertCLILatched(t *testing.T, sc reproCLISwap, exit int, stdout, stderr string) {
	t.Helper()
	t.Logf("exit=%d stdout=%q stderr=%q", exit, stdout, stderr)
	if _, err := os.Lstat(sc.moved); err != nil {
		t.Fatalf("the output directory entry was never replaced: %v\nstdout=%q\nstderr=%q", err, stdout, stderr)
	}
	if exit != 1 {
		t.Errorf("%s: exit = %d, want 1", reproContractBinding, exit)
	}
	if stderr != "" {
		t.Errorf("%s: stderr = %q, want empty: a lost binding is a BLOCKED result, not a failed run", reproContractBinding, stderr)
	}
	wantHeader := "release-evidence: release_status=BLOCKED output=" + sc.outPath
	wantReason := "  blocked: " + reproLatchReason(sc.outPath)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) < 2 || lines[0] != wantHeader {
		t.Errorf("%s: stdout = %q, want it to start with %q", reproContractBinding, stdout, wantHeader)
		return
	}
	count := 0
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "  blocked: ") {
			t.Errorf("%s: stdout line %q is not a blocked reason", reproContractBinding, line)
		}
		if line == wantReason {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%s: stdout holds %d lines equal to %q, want exactly 1", reproContractBinding, count, wantReason)
	}
	m := readManifest(t, sc.moved)
	reasons := 0
	for _, r := range m.BlockedReasons {
		if r == reproLatchReason(sc.outPath) {
			reasons++
		}
	}
	if m.ReleaseStatus != StatusBLOCKED || reasons != 1 {
		t.Errorf("%s: manifest.json in %s = %s %q, want BLOCKED with exactly one reason for the lost binding", reproContractBinding, sc.moved, m.ReleaseStatus, m.BlockedReasons)
	}
	if m.OutputDir != sc.outPath {
		t.Errorf("%s: manifest output_dir = %q, want %q", reproContractBinding, m.OutputDir, sc.outPath)
	}
	reproAssertCompleteEvidence(t, sc.moved, m, 8)
}

// TestSecurityReproCLIOutputDirectoryReplacement runs the reproduction for
// finding A (CWE-59) end to end: the real CLI, the real createOutputDir and
// the real runner, in a synthetic git repository. A fake git first on PATH
// replaces the output directory during the collection. The decoy must stay
// exactly as it was.
func TestSecurityReproCLIOutputDirectoryReplacement(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == reproUnixMarker {
		os.Args = append([]string{os.Args[0]}, os.Args[4:]...)
		main()
		return
	}
	for _, swap := range []string{"symlink", "directory"} {
		t.Run(swap, func(t *testing.T) {
			sc := reproNewCLISwap(t, swap)
			before := reproSnapshot(t, sc.decoy)
			exit, stdout, stderr := sc.run(t, "^TestSecurityReproCLIOutputDirectoryReplacement$", reproUnixMarker)
			reproAssertCLILatched(t, sc, exit, stdout, stderr)
			reproAssertUntouched(t, sc.after, before, reproContractRedirect)
		})
	}
}

// TestCollectBindingStatusOnCLI asserts what the real CLI prints when the
// binding to its output directory was lost during the collection: exit code 1
// and the `release_status=BLOCKED` line with the reason for it, once.
func TestCollectBindingStatusOnCLI(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == reproStatusMarker {
		os.Args = append([]string{os.Args[0]}, os.Args[4:]...)
		main()
		return
	}
	for _, swap := range []string{"symlink", "directory"} {
		t.Run(swap, func(t *testing.T) {
			sc := reproNewCLISwap(t, swap)
			before := reproSnapshot(t, sc.decoy)
			exit, stdout, stderr := sc.run(t, "^TestCollectBindingStatusOnCLI$", reproStatusMarker)
			reproAssertCLILatched(t, sc, exit, stdout, stderr)
			reproAssertUntouched(t, sc.after, before, reproContractRedirect)
		})
	}
}
