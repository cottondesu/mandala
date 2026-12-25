package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Reproduction tests and contract guards from the security review of the
// release-evidence collector. A reproduction test failed on the baseline and
// demonstrated a finding; it now asserts the contract of the security design
// (design/security-design-consolidated.md, sections 4 and 5). A guard passed
// on the baseline and must keep passing after a fix. Every path is under
// t.TempDir(); the real checkout is never used as a source root.
//
// Findings covered:
//   - A (CWE-59): evidence writes can be redirected out of the selected
//     directory when another local account can replace entries in the output
//     parent. Once the published path is rebound, the run keeps writing only
//     into the directory it established, latches the mismatch, and ends
//     BLOCKED (exit code 1) with exactly one reason for it.
//   - E (CWE-276): the evidence directory and its files are readable by every
//     local account although they list checkout file names.

const (
	reproHelperMarker = "release-evidence-security-repro-helper"
	reproUnixMarker   = "release-evidence-security-repro-unix-helper"
	reproSentinel     = "sentinel owned by someone else\n"
	// reproTimeout bounds every call that could block.
	reproTimeout = 10 * time.Second

	reproContractRedirect = "release-evidence safety contract violated (finding A, CWE-59): " +
		"evidence must only be written into the directory createOutputDir established, " +
		"but a directory outside it changed"
	reproContractPlantedLink = "release-evidence safety contract violated (finding A, CWE-59): " +
		"a symbolic link planted in the output directory was followed and the file it points to was truncated or rewritten"
	reproContractPreexisting = "release-evidence contract guard: " +
		"an entry that already exists at the -output path is never written into"
	reproContractInsideRoot = "release-evidence contract guard: " +
		"-output inside the source root is rejected without creating anything"
	reproContractBinding = "release-evidence safety contract violated (finding A, CWE-59): " +
		"a lost output directory binding must end the run BLOCKED with exactly one reason for it, " +
		"and the run's complete evidence must exist in the directory this run wrote to"
)

// errReproSharingDenied reports that Windows refused to rename a directory
// this code holds a handle on. reproMoveDir returns it only for the exact
// native sharing violation on that exact rename.
var errReproSharingDenied = errors.New("the platform refused to rename a directory this code holds a handle on")

// reproSnapshot describes a directory tree: entry names, types, modes, sizes,
// file modification times and file contents. Two equal snapshots mean that no
// entry in the tree was created, removed, renamed or replaced and that no file
// was truncated or rewritten. A directory's own modification time is not
// recorded: moving a directory to another parent, which the tests themselves do
// to build a scenario, changes it without any write into the tree.
func reproSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	var visit func(path string)
	visit = func(path string) {
		info, err := os.Lstat(path)
		if err != nil {
			fmt.Fprintf(&b, "? %s: %v\n", path, err)
			return
		}
		rel, _ := filepath.Rel(dir, path)
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			fmt.Fprintf(&b, "l %s -> %s\n", rel, target)
		case info.IsDir():
			fmt.Fprintf(&b, "d %s mode=%04o\n", rel, info.Mode().Perm())
			entries, err := os.ReadDir(path)
			if err != nil {
				fmt.Fprintf(&b, "? %s: %v\n", rel, err)
				return
			}
			for _, e := range entries {
				visit(filepath.Join(path, e.Name()))
			}
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintf(&b, "? %s: %v\n", rel, err)
				return
			}
			fmt.Fprintf(&b, "f %s mode=%04o size=%d mtime=%d sha256=%s\n",
				rel, info.Mode().Perm(), len(data), info.ModTime().UnixNano(), sha256Hex(data))
		}
	}
	visit(dir)
	return b.String()
}

// reproAssertUntouched fails the test when dir no longer matches the snapshot
// taken before.
func reproAssertUntouched(t *testing.T, dir, before, contract string) {
	t.Helper()
	if after := reproSnapshot(t, dir); after != before {
		t.Errorf("%s\n%s changed:\n--- before ---\n%s--- after ---\n%s", contract, dir, before, after)
	}
}

// reproResolvedTempDir returns t.TempDir() with symbolic links resolved. On
// macOS the temporary directory is behind a symlink and createOutputDir
// publishes the resolved path, so tests must work with resolved paths.
func reproResolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// reproDir creates a directory with mode 0o755 directly below base, which must
// already exist.
func reproDir(t *testing.T, base, name string) string {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// reproSentinelFile writes a sentinel file with a fixed modification time, so
// a truncation or rewrite is visible on any file system.
func reproSentinelFile(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "sentinel")
	if err := os.WriteFile(path, []byte(reproSentinel), 0o644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1700000000, 0).UTC()
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
}

// reproSymlink creates a symbolic link. Only Windows without the
// SeCreateSymbolicLinkPrivilege privilege cannot create symbolic links at all;
// there, and only there, the symlink scenarios are skipped.
func reproSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && (errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), "1314")) {
			t.Skipf("this platform cannot create symbolic links (%v): the symlink scenario cannot be built here", err)
		}
		t.Fatalf("create symbolic link %s: %v", link, err)
	}
}

// reproOutputDir creates the output directory through the real
// createOutputDir, below a temporary parent that already exists. Its handles
// are closed when the test ends.
func reproOutputDir(t *testing.T) (root, parent string, out *outputDir) {
	t.Helper()
	requireACLVerifier(t)
	base := reproResolvedTempDir(t)
	root = reproDir(t, base, "source-root")
	parent = reproDir(t, base, "parent")
	out, err := createOutputDir(filepath.Join(parent, "evidence"), root)
	if err != nil {
		t.Fatalf("createOutputDir: %v", err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return root, parent, out
}

// reproCollector returns a Collector over an output directory that
// createOutputDir established.
func reproCollector(out *outputDir, root string, r *scriptedRunner) *Collector {
	c := &Collector{
		RepoRoot:      root,
		Output:        out,
		Candidate:     testCandidate,
		GoPath:        "go",
		Runner:        r,
		Ctx:           context.Background(),
		StartedUTC:    nowUTC(),
		ExpectedMinor: "1.27",
	}
	r.c = c
	return c
}

// reproCollect runs Collect under a 10 s deadline and returns its error.
func reproCollect(t *testing.T, c *Collector) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), reproTimeout)
	defer cancel()
	c.Ctx = ctx
	done := make(chan error, 1)
	go func() { done <- c.Collect() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("Collect did not return within 10 s")
		return nil
	}
}

// reproMoveDir renames a directory this code may hold a handle on. Windows can
// refuse that with a sharing violation. Only that exact native error on this
// exact rename is tolerated, and it is reported as errReproSharingDenied so the
// caller takes the sharing-denied branch. Every other error is returned as is.
func reproMoveDir(t *testing.T, from, to string) error {
	t.Helper()
	err := os.Rename(from, to)
	if err != nil && runtime.GOOS == "windows" && isSharingViolation(err) {
		return fmt.Errorf("%w: rename %s to %s: %v", errReproSharingDenied, from, to, err)
	}
	return err
}

// reproSharingDeniedControl is run whenever a scenario took the sharing-denied
// branch: the same rename of a directory no handle is held on must succeed,
// otherwise the refusal says nothing about the held handle.
func reproSharingDeniedControl(t *testing.T, base string) {
	t.Helper()
	from := reproDir(t, base, "control-unheld")
	if err := os.Rename(from, from+"-moved"); err != nil {
		t.Fatalf("sharing-denied control: renaming a directory no handle is held on failed too (%v); the refused rename proves nothing here", err)
	}
}

// reproSwapRunner returns a scripted runner whose first call, which follows
// the first persist(), performs the swap: the output directory is established
// and no capture has been written yet.
func reproSwapRunner(swap func() error) (r *scriptedRunner, swapped *bool, swapErr *error) {
	var happened bool
	var failure error
	r = &scriptedRunner{script: baseScript()}
	r.hook = func(callNo int, key string, c *Collector) {
		if callNo != 1 {
			return
		}
		failure = swap()
		happened = true
	}
	return r, &happened, &failure
}

// reproCheckSwap reports whether the swap really happened during the run, so a
// test cannot pass because the scenario was never built. It returns true only
// when the exact rename of the held directory was refused with the native
// sharing violation, after running the control for that branch.
func reproCheckSwap(t *testing.T, swapped bool, swapErr error, calls int) (sharingDenied bool) {
	t.Helper()
	if !swapped {
		t.Fatalf("the output directory entry was never replaced (%d runner calls)", calls)
	}
	if swapErr == nil {
		return false
	}
	if !errors.Is(swapErr, errReproSharingDenied) {
		t.Fatalf("replace the output directory entry: %v", swapErr)
	}
	reproSharingDeniedControl(t, t.TempDir())
	return true
}

// reproLatchReason is the reason text of the design for a lost binding.
func reproLatchReason(published string) string {
	return "output directory binding was lost: the published path " + published +
		" no longer leads to the directory this run wrote to; files at that path may not be this run's evidence"
}

// reproAssertLatched asserts the latched contract of a run that passes every
// gate: the run ends BLOCKED with exactly one reason, the one for the lost
// binding, in memory, in the handle, and in the manifest this run wrote.
func reproAssertLatched(t *testing.T, c *Collector, out *outputDir, written string) {
	t.Helper()
	m := c.Manifest()
	want := reproLatchReason(out.path)
	if out.bindingErr == nil || out.bindingErr.Error() != want {
		t.Errorf("%s: latched error = %v, want %q", reproContractBinding, out.bindingErr, want)
	}
	if m.ReleaseStatus != StatusBLOCKED {
		t.Errorf("%s: release status = %q, want BLOCKED", reproContractBinding, m.ReleaseStatus)
	}
	if len(m.BlockedReasons) != 1 || m.BlockedReasons[0] != want {
		t.Errorf("%s: blocked reasons = %q, want exactly [%q]", reproContractBinding, m.BlockedReasons, want)
	}
	if m.Interrupted {
		t.Errorf("%s: the run reports an interrupt that never happened", reproContractBinding)
	}
	onDisk := readManifest(t, written)
	if onDisk.ReleaseStatus != StatusBLOCKED || len(onDisk.BlockedReasons) != 1 || onDisk.BlockedReasons[0] != want {
		t.Errorf("%s: manifest.json in %s = %s %q, want BLOCKED with exactly [%q]",
			reproContractBinding, written, onDisk.ReleaseStatus, onDisk.BlockedReasons, want)
	}
	summary, err := os.ReadFile(filepath.Join(written, "summary.md"))
	if err != nil {
		t.Errorf("%s: read summary.md in %s: %v", reproContractBinding, written, err)
	} else if !strings.Contains(string(summary), "Release status: BLOCKED") || !strings.Contains(string(summary), want) {
		t.Errorf("%s: summary.md in %s does not report BLOCKED with the reason:\n%s", reproContractBinding, written, summary)
	}
}

// reproAssertCompleteEvidence asserts that dir holds the complete collection
// the manifest describes: both reports as regular files and every capture a
// record names, with the recorded size and hash, wantCaptures of them, and no
// temporary file left behind.
func reproAssertCompleteEvidence(t *testing.T, dir string, m *Manifest, wantCaptures int) {
	t.Helper()
	const contract = "release-evidence safety contract (finding A, CWE-59): the run's complete reports and captures exist in the directory this run wrote to"
	for _, name := range []string{"manifest.json", "summary.md"} {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %s in %s is not a regular file: %v", contract, name, dir, err)
		}
	}
	var records []*CommandRecord
	records = append(records, m.Queries...)
	records = append(records, m.Commands...)
	captures := 0
	for _, rec := range records {
		for _, cap := range []struct {
			file, sha string
			size      int
		}{
			{rec.StdoutFile, rec.StdoutSHA256, rec.StdoutBytes},
			{rec.StderrFile, rec.StderrSHA256, rec.StderrBytes},
		} {
			if cap.file == "" {
				continue
			}
			captures++
			data, err := os.ReadFile(filepath.Join(dir, cap.file))
			if err != nil {
				t.Errorf("%s: capture %s is missing in %s: %v", contract, cap.file, dir, err)
				continue
			}
			if sha256Hex(data) != cap.sha || len(data) != cap.size {
				t.Errorf("%s: capture %s in %s does not match the manifest (size %d, want %d)", contract, cap.file, dir, len(data), cap.size)
			}
		}
	}
	if captures != wantCaptures {
		t.Errorf("%s: the manifest names %d captures, want %d", contract, captures, wantCaptures)
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Errorf("%s: read %s: %v", contract, dir, err)
	} else if len(entries) != wantCaptures+2 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("%s: %d entries in %s (%q), want the %d captures and the two reports and nothing else", contract, len(entries), dir, names, wantCaptures)
	}
}

// reproAssertCompletedAtOrigin is the sharing-denied branch: the rename was
// refused, the published path still leads to the directory this run wrote to,
// and the run completed there without a latch.
func reproAssertCompletedAtOrigin(t *testing.T, c *Collector, out *outputDir) {
	t.Helper()
	m := c.Manifest()
	if m.ReleaseStatus != StatusPASS || out.bindingErr != nil {
		t.Errorf("sharing-denied branch: release status = %q, latched error = %v; want PASS and no latch because the published path was never replaced", m.ReleaseStatus, out.bindingErr)
	}
	entries, err := os.ReadDir(out.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 26 { // 12 records with .stdout and .stderr, manifest.json, summary.md
		t.Errorf("sharing-denied branch: %d entries in the evidence directory, want 26", len(entries))
	}
	reproAssertCompleteEvidence(t, out.path, m, 24)
}

// reproScenario is one way for another local account to redirect the writes
// after the output directory was established.
type reproScenario struct {
	decoy    string        // directory the writes are redirected to
	after    func() string // where that directory is once the swap happened
	original func() string // where the directory this run wrote to is once the swap happened
	swap     func() error  // the swap itself
}

// TestSecurityReproOutputDirectoryReplacement is the reproduction for finding
// A (CWE-59). Once the output directory is established, a local account that
// can replace entries in the output parent swaps the directory for a symlink
// to a decoy, swaps an ancestor for a symlink, or moves a directory of its own
// into place. The decoy must stay exactly as it was, the run must write its
// complete evidence only into the directory it established, and it must end
// BLOCKED with exactly one reason for the lost binding.
func TestSecurityReproOutputDirectoryReplacement(t *testing.T) {
	cases := []struct {
		name string
		set  func(t *testing.T, parent, outDir string) reproScenario
	}{
		{"symlink", func(t *testing.T, parent, outDir string) reproScenario {
			base := filepath.Dir(parent)
			decoy := reproDir(t, base, "decoy")
			reproSentinelFile(t, decoy)
			link := filepath.Join(base, "planted-link")
			reproSymlink(t, decoy, link)
			moved := filepath.Join(base, "evidence-moved")
			return reproScenario{
				decoy:    decoy,
				after:    func() string { return decoy },
				original: func() string { return moved },
				swap: func() error {
					if err := reproMoveDir(t, outDir, moved); err != nil {
						return err
					}
					return os.Rename(link, outDir)
				},
			}
		}},
		{"ancestor_symlink", func(t *testing.T, parent, outDir string) reproScenario {
			base := filepath.Dir(parent)
			decoy := reproDir(t, reproDir(t, base, "decoy-parent"), "evidence")
			reproSentinelFile(t, decoy)
			link := filepath.Join(base, "planted-link")
			reproSymlink(t, filepath.Dir(decoy), link)
			moved := filepath.Join(base, "parent-moved", "evidence")
			return reproScenario{
				decoy:    decoy,
				after:    func() string { return decoy },
				original: func() string { return moved },
				swap: func() error {
					if err := reproMoveDir(t, parent, filepath.Join(base, "parent-moved")); err != nil {
						return err
					}
					return os.Rename(link, parent)
				},
			}
		}},
		{"directory", func(t *testing.T, parent, outDir string) reproScenario {
			base := filepath.Dir(parent)
			decoy := reproDir(t, base, "attacker-out")
			reproSentinelFile(t, decoy)
			moved := filepath.Join(base, "evidence-moved")
			return reproScenario{
				decoy:    decoy,
				after:    func() string { return outDir },
				original: func() string { return moved },
				swap: func() error {
					if err := reproMoveDir(t, outDir, moved); err != nil {
						return err
					}
					return os.Rename(decoy, outDir)
				},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, parent, out := reproOutputDir(t)
			sc := tc.set(t, parent, out.path)
			before := reproSnapshot(t, sc.decoy)
			r, swapped, swapErr := reproSwapRunner(sc.swap)
			c := reproCollector(out, root, r)
			err := reproCollect(t, c)
			t.Logf("Collect error: %v; runner calls: %d", err, len(r.calls))
			if reproCheckSwap(t, *swapped, *swapErr, len(r.calls)) {
				reproAssertCompletedAtOrigin(t, c, out)
				reproAssertUntouched(t, sc.decoy, before, reproContractRedirect)
				return
			}
			// Reports continue through the retained directory: Collect itself does not fail.
			if err != nil {
				t.Errorf("%s: Collect error = %v, want nil (the reports are written into the retained directory)", reproContractBinding, err)
			}
			reproAssertUntouched(t, sc.after(), before, reproContractRedirect)
			reproAssertLatched(t, c, out, sc.original())
			reproAssertCompleteEvidence(t, sc.original(), c.Manifest(), 24)
		})
	}
}

// TestSecurityReproPlantedSymlink is the second reproduction for finding A
// (CWE-59). The output directory entry was replaced by a directory another
// local account controls. It holds a symbolic link under a fixed name the
// collector writes through; the file the link points to must never be
// truncated or rewritten, and the attacker's directory must not be written
// into at all. The two "guard" cases cover the final names, which the baseline
// already replaced instead of following.
func TestSecurityReproPlantedSymlink(t *testing.T) {
	cases := []struct {
		name    string
		planted string
	}{
		{name: "manifest.json.tmp", planted: "manifest.json.tmp"},
		{name: "summary.md.tmp", planted: "summary.md.tmp"},
		{name: "capture 07-initial-head.stdout", planted: "07-initial-head.stdout"},
		{name: "capture 07-initial-head.stderr", planted: "07-initial-head.stderr"},
		{name: "guard manifest.json", planted: "manifest.json"},
		{name: "guard summary.md", planted: "summary.md"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, parent, out := reproOutputDir(t)
			base := filepath.Dir(parent)
			// A file the releasing account can write, outside the output directory.
			victimDir := reproDir(t, base, "victim-files")
			reproSentinelFile(t, victimDir)
			// The attacker's directory, with one planted link.
			attackerDir := reproDir(t, base, "attacker-out")
			reproSymlink(t, filepath.Join(victimDir, "sentinel"), filepath.Join(attackerDir, tc.planted))
			before := reproSnapshot(t, victimDir)
			attackerBefore := reproSnapshot(t, attackerDir)
			moved := filepath.Join(base, "evidence-moved")
			r, swapped, swapErr := reproSwapRunner(func() error {
				if err := reproMoveDir(t, out.path, moved); err != nil {
					return err
				}
				return os.Rename(attackerDir, out.path)
			})
			c := reproCollector(out, root, r)
			err := reproCollect(t, c)
			t.Logf("Collect error: %v; runner calls: %d", err, len(r.calls))
			if reproCheckSwap(t, *swapped, *swapErr, len(r.calls)) {
				reproAssertCompletedAtOrigin(t, c, out)
				reproAssertUntouched(t, victimDir, before, reproContractPlantedLink)
				reproAssertUntouched(t, attackerDir, attackerBefore, reproContractRedirect)
				return
			}
			reproAssertUntouched(t, victimDir, before, reproContractPlantedLink)
			// The attacker's directory now sits at the published path; it is not written into either.
			reproAssertUntouched(t, out.path, attackerBefore, reproContractRedirect)
			if err != nil {
				t.Errorf("%s: Collect error = %v, want nil (the reports are written into the retained directory)", reproContractBinding, err)
			}
			reproAssertLatched(t, c, out, moved)
			reproAssertCompleteEvidence(t, moved, c.Manifest(), 24)
		})
	}
}

// TestSecurityReproPreexistingOutputEntry is a contract guard: an entry that
// already exists at the -output path is never written into, whatever its type.
func TestSecurityReproPreexistingOutputEntry(t *testing.T) {
	requireACLVerifier(t)
	cases := []struct {
		name  string
		plant func(t *testing.T, base, outPath string)
	}{
		{"directory", func(t *testing.T, base, outPath string) {
			if err := os.Mkdir(outPath, 0o755); err != nil {
				t.Fatal(err)
			}
			reproSentinelFile(t, outPath)
		}},
		{"file", func(t *testing.T, base, outPath string) {
			if err := os.WriteFile(outPath, []byte("earlier evidence\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, base, outPath string) {
			decoy := reproDir(t, base, "decoy")
			reproSentinelFile(t, decoy)
			reproSymlink(t, decoy, outPath)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := reproResolvedTempDir(t)
			root := reproDir(t, base, "source-root")
			parent := reproDir(t, base, "parent")
			outPath := filepath.Join(parent, "evidence")
			tc.plant(t, base, outPath)
			before := reproSnapshot(t, base)
			_, err := createOutputDir(outPath, root)
			if err == nil || !strings.Contains(err.Error(), "already exists") {
				t.Errorf("%s: createOutputDir error = %v, want \"already exists\"", reproContractPreexisting, err)
			}
			reproAssertUntouched(t, base, before, reproContractPreexisting)
		})
	}
}

// reproGitTool runs git in throwaway repositories with an environment that
// selects no repository and reads no user or system configuration.
type reproGitTool struct {
	path string
	home string
}

func reproNewGit(t *testing.T) reproGitTool {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git is not available: %v", err)
	}
	return reproGitTool{path: path, home: t.TempDir()}
}

// run executes git in dir. It fails the test if git does not exit within 10 s.
func (g reproGitTool) run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), reproTimeout)
	defer cancel()
	argv := append([]string{"-c", "core.autocrlf=false", "-c", "core.excludesFile=", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, g.path, argv...)
	cmd.Env = g.env(filepath.Dir(g.path))
	cmd.WaitDelay = reproTimeout
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("git %s did not exit within 10 s", strings.Join(args, " "))
	}
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// env returns a copy of the environment without variables that select a
// repository or a git configuration, with the given PATH and extras appended.
func (g reproGitTool) env(path string, extra ...string) []string {
	drop := []string{"PATH=", "HOME=", "GIT_", "REPRO_"}
	env := make([]string, 0, len(os.Environ())+len(extra))
	for _, kv := range os.Environ() {
		skip := false
		for _, d := range drop {
			if strings.HasPrefix(kv, d) {
				skip = true
				break
			}
		}
		if !skip {
			env = append(env, kv)
		}
	}
	return append(append(env, "PATH="+path, "HOME="+g.home, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0"), extra...)
}

// reproSyntheticRepo creates a throwaway git repository with one commit. It is
// never the real checkout.
func reproSyntheticRepo(t *testing.T, g reproGitTool) string {
	t.Helper()
	root := reproResolvedTempDir(t)
	g.run(t, root, "init", "--quiet")
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"README.md", filepath.Join("a", "b", "keep")} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("synthetic\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g.run(t, root, "add", "--all", ".")
	g.run(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"commit", "--quiet", "--message", "synthetic")
	return root
}

// reproRunHelper runs the real CLI in a child process through the helper entry
// of the named test. The child is killed if it does not exit within 10 s.
func reproRunHelper(t *testing.T, test, marker, cwd string, env []string, args ...string) (exit int, stdout, stderr string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), reproTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, append([]string{"-test.run=" + test, "--", marker}, args...)...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.WaitDelay = reproTimeout
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("launch the release-evidence CLI subprocess: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("the release-evidence CLI did not exit within 10 s; stdout=%q stderr=%q", out.String(), errb.String())
	}
	return cmd.ProcessState.ExitCode(), out.String(), errb.String()
}

// reproWantRefusal asserts that the CLI refused the request: exit code 1,
// the reason on stderr and nothing on stdout.
func reproWantRefusal(t *testing.T, exit int, stdout, stderr, wantText, contract string) {
	t.Helper()
	t.Logf("exit=%d stdout=%q stderr=%q", exit, stdout, stderr)
	if exit != 1 {
		t.Errorf("%s: exit = %d, want 1", contract, exit)
	}
	if !strings.Contains(stderr, wantText) {
		t.Errorf("%s: stderr = %q, want it to contain %q", contract, stderr, wantText)
	}
	if stdout != "" {
		t.Errorf("%s: stdout = %q, want empty", contract, stdout)
	}
}

// TestSecurityReproCLIHelper runs the real CLI in a child process through the
// helper entry below (the same pattern as TestCLIArguments), inside synthetic
// git repositories. Both cases are contract guards.
func TestSecurityReproCLIHelper(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[2] == "--" && os.Args[3] == reproHelperMarker {
		os.Args = append([]string{os.Args[0]}, os.Args[4:]...)
		main()
		return
	}
	requireACLVerifier(t)

	t.Run("pre-existing output entry is never written into", func(t *testing.T) {
		g := reproNewGit(t)
		repo := reproSyntheticRepo(t, g)
		base := reproResolvedTempDir(t)
		outPath := filepath.Join(reproDir(t, base, "parent"), "evidence")
		if err := os.Mkdir(outPath, 0o755); err != nil {
			t.Fatal(err)
		}
		reproSentinelFile(t, outPath)
		before := reproSnapshot(t, base)
		exit, stdout, stderr := reproRunHelper(t, "^TestSecurityReproCLIHelper$", reproHelperMarker, repo, g.env(filepath.Dir(g.path)),
			"-output", outPath, "-candidate", strings.Repeat("a", 40),
			"-go", filepath.Join(base, "missing-go"), "-expected-go-minor", "1.27")
		reproWantRefusal(t, exit, stdout, stderr, "already exists", reproContractPreexisting)
		reproAssertUntouched(t, base, before, reproContractPreexisting)
	})

	t.Run("-output inside the source root creates nothing", func(t *testing.T) {
		g := reproNewGit(t)
		repo := reproSyntheticRepo(t, g)
		base := reproResolvedTempDir(t)
		alias := filepath.Join(base, "alias")
		reproSymlink(t, repo, alias)
		cases := []struct {
			name string
			path string
		}{
			{"the root itself", repo},
			{"a direct child", filepath.Join(repo, "ev")},
			{"below an existing child", filepath.Join(repo, "a", "b", "ev")},
			{"behind a symlink to the root", filepath.Join(alias, "ev")},
		}
		for _, tc := range cases {
			before := reproSnapshot(t, repo)
			exit, stdout, stderr := reproRunHelper(t, "^TestSecurityReproCLIHelper$", reproHelperMarker, repo, g.env(filepath.Dir(g.path)),
				"-output", tc.path, "-candidate", strings.Repeat("a", 40),
				"-go", filepath.Join(base, "missing-go"), "-expected-go-minor", "1.27")
			reproWantRefusal(t, exit, stdout, stderr, "inside the source root", reproContractInsideRoot)
			reproAssertUntouched(t, repo, before, reproContractInsideRoot)
		}
		if status := g.run(t, repo, "status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Errorf("%s: git status --porcelain --untracked-files=all = %q, want empty", reproContractInsideRoot, status)
		}
	})
}
