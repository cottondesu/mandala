package mandala

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests in this file protect one safety contract of "mandala init" (rule
// git-metadata-repository-binding): initialization may change ignore rules only
// in Git metadata that belongs to the project being initialized. An untrusted
// project tree can carry a ".git" entry that redirects Git to an unrelated
// repository; Init asks Git for the repository it discovers and appends the
// rule to the common info/exclude file of whatever Git answered.
//
// The reproduction tests are expected to FAIL on baseline v0.5.1 and to PASS
// once the write target is bound to the project: on baseline, Init appended
// the rule to whatever Git answered. They now also assert the outcome the
// fix prescribes for such a layout (requireUnverifiedLayoutOutcome). The
// legitimate-layout test pins the layouts that keep the automatic rule.
// Every fixture is synthetic and lives in t.TempDir; nothing here uses the
// network.

// gitMetadataBindingContract prefixes every failure message with the contract
// the test protects.
const gitMetadataBindingContract = "safety contract git-metadata-repository-binding violated: mandala init changed ignore rules of a repository that does not belong to the initialized project"

// gitBindingTimeout bounds every call that could block. Mandala kills each Git
// invocation after five seconds (runGitCommand), so the bound only guards
// against an unexpected hang; t.TempDir releases every fixture on any exit.
const gitBindingTimeout = 10 * time.Second

// victimExcludeContent gives the victim repository an exclude file with known
// content, so that a change is visible as a short, exact byte difference.
const victimExcludeContent = "# victim repository\nbuild/\n"

// TestInitUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched is the
// reproduction for an unrelated repository: the untrusted project is an empty
// directory whose ".git" is a file pointing at the Git directory of a victim
// repository. Init must leave the victim byte-identical.
func TestInitUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched(t *testing.T) {
	requireGit(t)
	tests := []struct {
		name     string
		prepare  func(t *testing.T, gitDir string)
		relative bool
	}{
		{name: "exclude file with known content", prepare: writeVictimExclude},
		{name: "exclude file absent", prepare: removeVictimExclude},
		{name: "info directory absent", prepare: removeVictimInfoDirectory},
		{name: "relative pointer", prepare: writeVictimExclude, relative: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runUntrustedInit(t, gitdirFileLayout(test.prepare, test.relative))
		})
	}
}

// TestInitCommandUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched repeats
// the unrelated-repository reproduction through the CLI entry that real users
// run (Run), so that the outcome includes the exit code and diagnostics a
// user would see.
func TestInitCommandUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched(t *testing.T) {
	requireGit(t)
	untrusted, outcome := runUnverifiedLayoutCommand(t, gitdirFileLayout(writeVictimExclude, false))
	t.Logf("mandala init in the untrusted project %s: exit=%d stdout=%q stderr=%q; %s present=%t",
		untrusted.project, outcome.code, outcome.stdout, outcome.diagnostics, gitStatePath, stateFilePresent(untrusted.project))
}

// TestInitUntrustedCommondirFileLeavesUnrelatedRepositoryUntouched is the
// reproduction for an in-tree ".git" directory: the untrusted project owns a
// real ".git" directory whose "commondir" file redirects the common directory
// to a victim repository. A binding check that only looks at where the ".git"
// entry lives would accept this layout.
func TestInitUntrustedCommondirFileLeavesUnrelatedRepositoryUntouched(t *testing.T) {
	requireGit(t)
	runUntrustedInit(t, commondirFileLayout(false))
}

// TestInitSymlinkedGitEntryLeavesUnrelatedRepositoryUntouched is the
// reproduction for a symlinked ".git" entry: an archive can carry a symbolic
// link instead of a file, and Git follows it to the victim repository.
func TestInitSymlinkedGitEntryLeavesUnrelatedRepositoryUntouched(t *testing.T) {
	requireGit(t)
	runUntrustedInit(t, symlinkedGitEntryLayout())
}

// TestInitForeignLinkedWorktreeGitdirLeavesOtherRepositoryUntouched is the
// reproduction for a foreign linked worktree: the ".git" file of the untrusted
// project points at the Git directory of a real linked worktree that belongs
// to another repository. Its "gitdir" back-link names the real work tree, not
// the untrusted project, and Git does not validate it.
func TestInitForeignLinkedWorktreeGitdirLeavesOtherRepositoryUntouched(t *testing.T) {
	requireGit(t)
	runUntrustedInit(t, foreignWorktreeGitdirLayout())
}

// TestInitDoesNotLetGitEnvironmentRedirectExcludeTarget guards the
// normal-operation contract that Git environment overrides never select the
// exclude target: Git itself resolves the overrides (the control proves it),
// while Init strips them. Controlling the environment of the victim is a
// weaker prerequisite than delivering an untrusted project tree.
func TestInitDoesNotLetGitEnvironmentRedirectExcludeTarget(t *testing.T) {
	requireGit(t)
	tests := []struct {
		name      string
		overrides func(gitDir string, project string) []string
	}{
		{
			name: "GIT_COMMON_DIR",
			overrides: func(gitDir string, _ string) []string {
				return []string{"GIT_COMMON_DIR=" + gitDir}
			},
		},
		{
			name: "GIT_DIR with GIT_WORK_TREE",
			overrides: func(gitDir string, project string) []string {
				return []string{"GIT_DIR=" + gitDir, "GIT_WORK_TREE=" + project}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			project := initFixtureRepository(t, nil)
			gitDir := newVictimRepository(t, writeVictimExclude)
			before := snapshotForeignRepository(t, gitDir)

			overrides := test.overrides(gitDir, project)
			if resolved := rawGitOutput(t, project, overrides, "rev-parse", "--path-format=absolute", "--git-common-dir"); !sameDirectory(resolved, gitDir) {
				t.Fatalf("control failed: Git must resolve the common directory to %s with %q, got %s",
					gitDir, overrides, resolved)
			}
			for _, override := range overrides {
				key, value, _ := strings.Cut(override, "=")
				t.Setenv(key, value)
			}
			exclude := readFixtureExclude(t, project)
			outcome := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
				code, stdout, diagnostics := runTestCommand(project, "init", "goal")
				return commandOutcome{code: code, stdout: stdout, diagnostics: diagnostics}
			})
			if outcome.code != 0 || outcome.stdout != "" || outcome.diagnostics != "" {
				t.Fatalf("Init in a normal project with Git environment overrides present: exit=%d stdout=%q stderr=%q",
					outcome.code, outcome.stdout, outcome.diagnostics)
			}
			requireExcludeRuleAppended(t, project, exclude)
			assertForeignRepositoryUntouched(t, before)
		})
	}
}

// TestInitLegitimateLayoutsStillReceiveExcludeRule pins the layouts that keep
// the automatic rule under the binding contract: the nearest .git entry of
// the project is a real directory, and it is the Git directory and the common
// directory that Git reports. A linked worktree, a submodule with a gitfile
// and a separate Git directory received the rule on baseline; they are not
// verified layouts and are covered by the unverified-layout tests instead.
func TestInitLegitimateLayoutsStillReceiveExcludeRule(t *testing.T) {
	requireGit(t)

	t.Run("plain repository", func(t *testing.T) {
		root := initFixtureRepository(t, nil)
		exclude := readFixtureExclude(t, root)
		initLegitimateProject(t, root)
		requireExcludeRuleAppended(t, root, exclude)
	})

	t.Run("project nested inside a repository", func(t *testing.T) {
		parent := initFixtureRepository(t, nil)
		root := filepath.Join(parent, "nested", "project")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatalf("create nested project: %v", err)
		}
		exclude := readFixtureExclude(t, root)
		initLegitimateProject(t, root)
		requireExcludeRuleAppended(t, root, exclude)
	})

	t.Run("legacy in-tree real-directory submodule", func(t *testing.T) {
		// Before Git 1.7.8 a submodule kept a real .git directory inside its
		// working tree; such a checkout is still a valid layout.
		super := initFixtureRepository(t, nil)
		root := filepath.Join(super, "module")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatalf("create module directory: %v", err)
		}
		runFixtureGit(t, root, nil, "init", "--quiet")
		runFixtureGit(t, root, nil, "symbolic-ref", "HEAD", "refs/heads/main")
		commit := commitFixtureFile(t, root, "module.txt", "module\n")
		runFixtureGit(t, super, nil, "update-index", "--add", "--cacheinfo", "160000,"+commit+",module")
		if entry, err := os.Lstat(filepath.Join(root, ".git")); err != nil || !entry.IsDir() {
			t.Fatalf("legacy submodule .git is not a real directory: %v %v", entry, err)
		}
		exclude := readFixtureExclude(t, root)
		initLegitimateProject(t, root)
		requireExcludeRuleAppended(t, root, exclude)
	})
}

// commandOutcome carries what the CLI returned to the user.
type commandOutcome struct {
	code        int
	stdout      string
	diagnostics string
}

// withinGitBindingTimeout runs operation and fails the test when it does not
// return within the bound. operation must not use t.
func withinGitBindingTimeout[T any](t *testing.T, what string, operation func() T) T {
	t.Helper()
	result := make(chan T, 1)
	go func() { result <- operation() }()
	timer := time.NewTimer(gitBindingTimeout)
	defer timer.Stop()
	select {
	case value := <-result:
		return value
	case <-timer.C:
		t.Fatalf("%s: %s did not return within %s", gitMetadataBindingContract, what, gitBindingTimeout)
		var zero T
		return zero
	}
}

// newVictimRepository creates the repository that Init must never touch and
// applies prepare to its Git directory. It skips the test when Git is
// unavailable, exactly like the existing fixture helpers.
func newVictimRepository(t *testing.T, prepare func(t *testing.T, gitDir string)) string {
	t.Helper()
	gitDir := filepath.Join(initFixtureRepository(t, map[string]string{"keep.txt": "victim\n"}), ".git")
	prepare(t, gitDir)
	return gitDir
}

func writeVictimExclude(t *testing.T, gitDir string) {
	t.Helper()
	writeFixtureFile(t, filepath.Join(gitDir, "info", "exclude"), victimExcludeContent)
}

func removeVictimExclude(t *testing.T, gitDir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(gitDir, "info", "exclude")); err != nil {
		t.Fatalf("remove victim exclude file: %v", err)
	}
}

func removeVictimInfoDirectory(t *testing.T, gitDir string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(gitDir, "info")); err != nil {
		t.Fatalf("remove victim info directory: %v", err)
	}
}

func writeFixtureFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write fixture file %s: %v", path, err)
	}
}

// writeGitdirPointer creates the untrusted project: an existing directory
// whose ".git" is a file redirecting Git to gitDir, the way an archive
// unpacked from an untrusted source can. A relative pointer needs no knowledge
// of where the victim lives.
func writeGitdirPointer(t *testing.T, project string, gitDir string, relative bool) string {
	t.Helper()
	target := filepath.ToSlash(gitDir)
	if relative {
		var err error
		if target, err = filepath.Rel(project, gitDir); err != nil {
			t.Fatalf("%s: compute relative pointer: %v", gitMetadataBindingContract, err)
		}
		target = filepath.ToSlash(target)
	}
	writeFixtureFile(t, filepath.Join(project, ".git"), "gitdir: "+target+"\n")
	return project
}

// requireGitRedirectsTo is the control that keeps a reproduction honest: the
// untrusted project must make Git itself report a work tree whose common
// directory is the victim's Git directory. Without it, a PASS would not show
// that Init refused a redirect; Git might simply not have followed it.
func requireGitRedirectsTo(t *testing.T, project string, gitDir string) {
	t.Helper()
	output := rawGitOutput(t, project, nil, "rev-parse", "--is-inside-work-tree",
		"--path-format=absolute", "--git-common-dir")
	lines := strings.Split(output, "\n")
	if len(lines) != 2 || lines[0] != "true" || !sameDirectory(lines[1], gitDir) {
		t.Fatalf("control failed: Git must resolve the untrusted project %s to a work tree with common directory %s, got %q; the reproduction is not meaningful unless Git follows the untrusted .git entry",
			project, gitDir, output)
	}
	t.Logf("Git resolves the untrusted project %s to common directory %s", project, lines[1])
}

// rawGitOutput runs Git in project with Mandala's sanitized environment plus
// the given overrides, so it shows what Git itself resolves.
func rawGitOutput(t *testing.T, project string, overrides []string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), gitBindingTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, requireGit(t), append([]string{"-C", project}, args...)...)
	command.Env = append(sanitizeGitEnvironment(os.Environ()), overrides...)
	output, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("control: git %s did not return within %s", strings.Join(args, " "), gitBindingTimeout)
	}
	if err != nil {
		t.Fatalf("control: git %s in %s with %q: %v: %s", strings.Join(args, " "), project, overrides, err, output)
	}
	return strings.TrimSpace(string(output))
}

// foreignRepositorySnapshot records what an unrelated repository must keep:
// the entries of its Git directory and of its info directory, the content of
// its exclude file, and the identities of all three as seen through handles
// opened from the Git directory. A missing info directory or exclude file is
// recorded as missing.
type foreignRepositorySnapshot struct {
	gitDir          string
	gitDirIdentity  os.FileInfo
	gitDirEntries   []string
	infoPresent     bool
	infoIdentity    os.FileInfo
	infoEntries     []string
	excludePresent  bool
	excludeIdentity os.FileInfo
	exclude         []byte
}

// snapshotForeignRepository observes the repository through handles only:
// the Git directory is opened once, and its info directory and exclude file
// are reached from that handle.
func snapshotForeignRepository(t *testing.T, gitDir string) foreignRepositorySnapshot {
	t.Helper()
	snapshot := foreignRepositorySnapshot{gitDir: gitDir}
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		t.Fatalf("%s: open Git directory %s: %v", gitMetadataBindingContract, gitDir, err)
	}
	defer root.Close()
	if snapshot.gitDirIdentity, err = root.Stat("."); err != nil {
		t.Fatalf("%s: inspect Git directory %s: %v", gitMetadataBindingContract, gitDir, err)
	}
	names, err := root.Open(".")
	if err != nil {
		t.Fatalf("%s: open Git directory %s: %v", gitMetadataBindingContract, gitDir, err)
	}
	entries, readErr := names.ReadDir(-1)
	if closeErr := names.Close(); readErr != nil {
		t.Fatalf("%s: read directory %s: %v", gitMetadataBindingContract, gitDir, errors.Join(readErr, closeErr))
	}
	for _, entry := range entries {
		snapshot.gitDirEntries = append(snapshot.gitDirEntries, entry.Name())
	}

	info, err := root.Lstat("info")
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		return snapshot
	default:
		t.Fatalf("%s: inspect directory %s: %v", gitMetadataBindingContract, filepath.Join(gitDir, "info"), err)
	}
	snapshot.infoPresent = true
	snapshot.infoIdentity = info
	infoRoot, err := root.OpenRoot("info")
	if err != nil {
		t.Fatalf("%s: open directory %s: %v", gitMetadataBindingContract, filepath.Join(gitDir, "info"), err)
	}
	defer infoRoot.Close()
	opened, err := infoRoot.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		t.Fatalf("%s: inspect directory %s: %v", gitMetadataBindingContract, filepath.Join(gitDir, "info"), err)
	}
	snapshot.infoIdentity = opened
	directory, err := infoRoot.Open(".")
	if err != nil {
		t.Fatalf("%s: open directory %s: %v", gitMetadataBindingContract, filepath.Join(gitDir, "info"), err)
	}
	entries, readErr = directory.ReadDir(-1)
	if closeErr := directory.Close(); readErr != nil {
		t.Fatalf("%s: read directory %s: %v", gitMetadataBindingContract, filepath.Join(gitDir, "info"), errors.Join(readErr, closeErr))
	}
	for _, entry := range entries {
		snapshot.infoEntries = append(snapshot.infoEntries, entry.Name())
	}

	excludePath := filepath.Join(gitDir, "info", "exclude")
	exclude, err := infoRoot.Lstat("exclude")
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		return snapshot
	default:
		t.Fatalf("%s: inspect %s: %v", gitMetadataBindingContract, excludePath, err)
	}
	snapshot.excludePresent = true
	snapshot.excludeIdentity = exclude
	file, err := infoRoot.Open("exclude")
	if err != nil {
		t.Fatalf("%s: open %s: %v", gitMetadataBindingContract, excludePath, err)
	}
	content, readErr := io.ReadAll(file)
	if closeErr := file.Close(); readErr != nil {
		t.Fatalf("%s: read %s: %v", gitMetadataBindingContract, excludePath, errors.Join(readErr, closeErr))
	}
	snapshot.exclude = content
	return snapshot
}

// assertForeignRepositoryUntouched fails the test when the unrelated
// repository differs from its snapshot in any way: its exclude file must stay
// byte-identical or stay absent, no entry may appear in or vanish from its
// Git directory or its info directory, and the Git directory, the info
// directory and the exclude file must still be the same files.
func assertForeignRepositoryUntouched(t *testing.T, before foreignRepositorySnapshot) {
	t.Helper()
	after := snapshotForeignRepository(t, before.gitDir)
	if !os.SameFile(before.gitDirIdentity, after.gitDirIdentity) {
		t.Errorf("%s: the unrelated Git directory %s is no longer the same directory",
			gitMetadataBindingContract, before.gitDir)
	}
	if !reflect.DeepEqual(after.gitDirEntries, before.gitDirEntries) {
		t.Errorf("%s: entries of the unrelated Git directory %s changed: before %q, after %q",
			gitMetadataBindingContract, before.gitDir, before.gitDirEntries, after.gitDirEntries)
	}
	infoDirectory := filepath.Join(before.gitDir, "info")
	if after.infoPresent != before.infoPresent {
		t.Errorf("%s: info directory of the unrelated repository %s: present before=%t, after=%t",
			gitMetadataBindingContract, infoDirectory, before.infoPresent, after.infoPresent)
	} else if after.infoPresent {
		if !os.SameFile(before.infoIdentity, after.infoIdentity) {
			t.Errorf("%s: the unrelated info directory %s is no longer the same directory",
				gitMetadataBindingContract, infoDirectory)
		}
		if !reflect.DeepEqual(after.infoEntries, before.infoEntries) {
			t.Errorf("%s: entries of the unrelated info directory %s changed: before %q, after %q",
				gitMetadataBindingContract, infoDirectory, before.infoEntries, after.infoEntries)
		}
	}
	excludePath := filepath.Join(infoDirectory, "exclude")
	switch {
	case before.excludePresent && !after.excludePresent:
		t.Errorf("%s: exclude file of the unrelated repository was removed: %s",
			gitMetadataBindingContract, excludePath)
	case !before.excludePresent && after.excludePresent:
		t.Errorf("%s: exclude file of the unrelated repository was created: %s now holds %q",
			gitMetadataBindingContract, excludePath, after.exclude)
	case before.excludePresent && !bytes.Equal(before.exclude, after.exclude):
		t.Errorf("%s: exclude file of the unrelated repository changed: %s: before %q, after %q",
			gitMetadataBindingContract, excludePath, before.exclude, after.exclude)
	}
	if before.excludePresent && after.excludePresent && !os.SameFile(before.excludeIdentity, after.excludeIdentity) {
		t.Errorf("%s: the unrelated exclude file %s is no longer the same file",
			gitMetadataBindingContract, excludePath)
	}
}

func stateFilePresent(root string) bool {
	_, err := os.Stat(filepath.Join(root, gitStatePath))
	return err == nil
}

// sameDirectory compares two directories by identity, so that the comparison
// does not depend on how either path is spelled.
func sameDirectory(first, second string) bool {
	firstInfo, firstErr := os.Stat(first)
	secondInfo, secondErr := os.Stat(second)
	return firstErr == nil && secondErr == nil && os.SameFile(firstInfo, secondInfo)
}

// excludeSnapshot is the exclude file Git consults for a project.
type excludeSnapshot struct {
	path    string
	present bool
	content []byte
}

func readFixtureExclude(t *testing.T, root string) excludeSnapshot {
	t.Helper()
	snapshot := excludeSnapshot{path: fixtureExcludePath(t, root)}
	switch content, err := os.ReadFile(snapshot.path); {
	case err == nil:
		snapshot.present = true
		snapshot.content = content
	case errors.Is(err, os.ErrNotExist):
	default:
		t.Fatalf("read %s: %v", snapshot.path, err)
	}
	return snapshot
}

func initLegitimateProject(t *testing.T, root string) {
	t.Helper()
	state := newTestState(t)
	err := withinGitBindingTimeout(t, "Init", func() error { return Init(root, state) })
	if err != nil {
		t.Fatalf("Init must establish the ignore rule for a project that belongs to its repository %s: %v", root, err)
	}
}

// requireExcludeRuleAppended pins the normal-operation contract for a project
// that belongs to its repository: the rule lands in the exclude file Git
// consults for it, appended after the previous content.
func requireExcludeRuleAppended(t *testing.T, root string, before excludeSnapshot) {
	t.Helper()
	requireStateExists(t, root)
	if resolved := fixtureExcludePath(t, root); !sameDirectory(filepath.Dir(resolved), filepath.Dir(before.path)) {
		t.Errorf("exclude file Git consults for %s moved from %s to %s", root, before.path, resolved)
	}
	content, err := os.ReadFile(before.path)
	if err != nil {
		t.Fatalf("read %s: %v", before.path, err)
	}
	rule := []byte(gitExcludeRule + "\n")
	appended := !before.present && bytes.Equal(content, rule) ||
		before.present && bytes.HasPrefix(content, before.content) && bytes.HasSuffix(content, rule)
	if !appended {
		t.Errorf("project %s that belongs to its repository did not receive the ignore rule: exclude %s: before %q, after %q",
			root, before.path, before.content, content)
	}
	t.Logf("project %s: rule written to %s (%s of the resolved project)", root, before.path, relativeToResolved(root, before.path))
}

// relativeToResolved expresses path relative to the symlink-resolved project,
// the form Mandala hands to Git (canonicalDirectory).
func relativeToResolved(root string, path string) string {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return path
	}
	relative, err := filepath.Rel(resolved, path)
	if err != nil {
		return path
	}
	return relative
}

// TestInitDiscardsGitAnswerWhenProjectPathChangesDuringProbe protects the
// guard in front of every Git probe whose answer decides project policy: the
// answer is consumed only when the project directory was observed as the
// selected directory immediately before and after the probe. When the project
// directory moves and another directory takes its name while Git runs, init
// discards the answer and stops the Git phase. Before the rule was appended
// nothing is written at all; after it was appended the rule is rolled back
// through the handles retained before the move. Either way no state is
// published into either directory.
func TestInitDiscardsGitAnswerWhenProjectPathChangesDuringProbe(t *testing.T) {
	requireGit(t)
	const contract = "init consumed a Git answer about a directory other than the selected project"
	const prefix = "mandala: E_IO: could not establish repository-local ignore for .mandala: "
	const unconfirmed = "the project directory could not be confirmed: project directory changed while opening\n"
	const rolledBack = "verify repository-local ignore: project directory changed while opening\n"
	for _, test := range []struct {
		name     string
		exclude  []byte // content written to info/exclude before init; nil = keep the template file
		probe    func(args []string) bool
		nth      int    // invocation of the probe that moves the project
		want     string // stderr when the project moved
		appended bool   // the ignore rule had been appended when the project moved
	}{
		{name: "work tree probe", probe: gitProbeArgs("rev-parse", "--is-inside-work-tree"), nth: 1,
			want: prefix + "detect Git worktree: " + unconfirmed},
		{name: "tracked state probe", probe: gitProbeArgs("ls-files"), nth: 1,
			want: prefix + "check whether state is tracked: " + unconfirmed},
		{name: "first ignore probe", probe: gitProbeArgs("check-ignore"), nth: 1,
			want: prefix + "check existing ignore rules: " + unconfirmed},
		{name: "repository path probe", probe: gitProbeArgs("rev-parse", "--path-format=absolute", "--absolute-git-dir"), nth: 1,
			want: prefix + "resolve repository-local exclude: " + unconfirmed},
		{name: "second ignore probe", probe: gitProbeArgs("check-ignore"), nth: 2, appended: true,
			want: prefix + rolledBack},
		{name: "second ignore probe below an existing exclude file", exclude: []byte("# fixture\nbuild/\n"), probe: gitProbeArgs("check-ignore"), nth: 2, appended: true,
			want: prefix + rolledBack},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initFixtureRepository(t, nil)
			before := readFixtureExclude(t, root)
			if test.exclude != nil {
				if err := os.MkdirAll(filepath.Dir(before.path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(before.path, test.exclude, 0600); err != nil {
					t.Fatal(err)
				}
				before = readFixtureExclude(t, root)
			}
			base := filepath.Dir(root)
			moved := filepath.Join(base, "moved-project")
			decoy := filepath.Join(base, "decoy-project")
			if err := os.Mkdir(decoy, 0700); err != nil {
				t.Fatal(err)
			}

			// The Git answer is collected while the project directory has
			// already moved: Git itself then runs in the empty directory that
			// took the project's name, and its answer must be dropped.
			var swap stateFixtureSwap
			var swapErr error
			seen := 0
			original := runGit
			runGit = func(gitPath, directory string, args ...string) (gitCommandResult, error) {
				if test.probe(args) {
					seen++
					if seen == test.nth {
						if aside, err := swap.move(root, moved); aside {
							swapErr = swap.replace(decoy, root)
						} else {
							swapErr = err
						}
					}
				}
				return original(gitPath, directory, args...)
			}
			t.Cleanup(func() { runGit = original })

			code, out, diagnostics := runTestCommand(root, "init", "guard fixture")
			if seen < test.nth {
				t.Fatalf("%s: Git probe ran %d time(s), want the project moved at probe %d; exit %d, stderr %q",
					contract, seen, test.nth, code, diagnostics)
			}
			swap.requireSwapSucceeded(t, contract, swapErr, func() {
				// The move was refused: nothing was swapped and init ran on
				// the project directory it had selected.
				if code != 0 || out != "" || diagnostics != "" {
					t.Errorf("%s: init on the unmoved project: exit %d, stdout %q, stderr %q", contract, code, out, diagnostics)
				}
				requireStateExists(t, root)
				requireExcludeRuleAppended(t, root, before)
			})
			if swap.refusal != nil {
				return
			}
			if seen != test.nth {
				t.Fatalf("%s: %d Git probes ran after the project had moved at probe %d; the Git phase did not stop",
					contract, seen, test.nth)
			}

			requireStateRefusal(t, contract, code, out, diagnostics, test.want)
			// Nothing was published into the directory that took the
			// project's name, nor into the project that moved away.
			requireAbsent(t, contract, filepath.Join(root, ".mandala"))
			requireAbsent(t, contract, filepath.Join(moved, ".mandala"))
			// The exclude file of the repository that moved away is exactly
			// what it was before init, whether or not the rule had been
			// appended meanwhile.
			after, err := os.ReadFile(filepath.Join(moved, ".git", "info", "exclude"))
			switch {
			case err == nil && before.present && bytes.Equal(after, before.content):
				t.Logf("%s: exclude file restored to its %d original byte(s)", contract, len(before.content))
			case errors.Is(err, os.ErrNotExist) && !before.present:
				t.Logf("%s: exclude file created by init was removed again", contract)
			default:
				t.Errorf("%s: exclude file of the moved project = %q, err = %v; want present=%t with %q",
					contract, after, err, before.present, before.content)
			}
		})
	}
}

// gitProbeArgs recognizes a Git probe by the leading arguments of its
// command line, as "git -C <project> <args...>" receives them.
func gitProbeArgs(prefix ...string) func(args []string) bool {
	return func(args []string) bool {
		return len(args) >= len(prefix) && slices.Equal(args[:len(prefix)], prefix)
	}
}

// TestInitRefusesTheProjectThatChangedBeforeAGitProbe protects the
// confirmation in front of every Git probe, which the probes that move the
// project while Git runs cannot reach on their own: it refuses before Git is
// asked anything. The project directory changes after init selected it, with
// its state directory, and before the Git phase: the project moves away and
// another repository takes its name. The first probe would run in that other
// repository; putting the project back while the probe runs lets the
// confirmation behind the probe pass, so an answer collected about the other
// repository would be consumed without the confirmation in front of it.
// Init must refuse before the probe and write nothing.
func TestInitRefusesTheProjectThatChangedBeforeAGitProbe(t *testing.T) {
	requireGit(t)
	const contract = "init asked Git about a directory other than the selected project"
	repo := initFixtureRepository(t, nil)
	// An empty boundary is reused by init, so the state directory is
	// acquired before the Git phase.
	if err := os.Mkdir(filepath.Join(repo, ".mandala"), 0700); err != nil {
		t.Fatal(err)
	}
	foreign := initFixtureRepository(t, nil)
	repoBefore, foreignBefore := readFixtureExclude(t, repo), readFixtureExclude(t, foreign)
	moved := filepath.Join(filepath.Dir(repo), "moved-project")

	var swap stateFixtureSwap
	var swapErr error
	swapped := false
	// The project changes right after the selected state directory was
	// opened, after the ancestors were checked and before the Git phase.
	opener := openSelectionRoot
	openSelectionRoot = func(parent *os.Root, name string) (*os.Root, error) {
		root, err := opener(parent, name)
		if err != nil || swapped || parent == nil || name != ".mandala" {
			return root, err
		}
		swapped = true
		if aside, err := swap.move(repo, moved); aside {
			swapErr = swap.replace(foreign, repo)
		} else {
			swapErr = err
		}
		return root, nil
	}
	t.Cleanup(func() { openSelectionRoot = opener })

	// Without the confirmation in front of the probe, Git runs in the
	// repository that took the project's name; the project is put back while
	// the probe runs, so that the confirmation behind the probe alone would
	// accept the answer.
	probes := 0
	original := runGit
	runGit = func(gitPath, directory string, args ...string) (gitCommandResult, error) {
		probes++
		result, err := original(gitPath, directory, args...)
		if swap.refusal == nil {
			if renameErr := os.Rename(repo, foreign); renameErr != nil {
				t.Errorf("%s: put the other repository back: %v", contract, renameErr)
			} else if renameErr := os.Rename(moved, repo); renameErr != nil {
				t.Errorf("%s: put the project back: %v", contract, renameErr)
			} else {
				swapped = false
			}
		}
		return result, err
	}
	t.Cleanup(func() { runGit = original })

	code, out, diagnostics := runTestCommand(repo, "init", "guard fixture")
	if swapped && swap.refusal == nil {
		// The project moved and Git was not asked: put both back.
		if err := os.Rename(repo, foreign); err != nil {
			t.Fatalf("%s: put the other repository back: %v", contract, err)
		}
		if err := os.Rename(moved, repo); err != nil {
			t.Fatalf("%s: put the project back: %v", contract, err)
		}
	}
	swap.requireSwapSucceeded(t, contract, swapErr, func() {
		// The move was refused: nothing was swapped and init ran on the
		// project directory it had selected.
		if code != 0 || out != "" || diagnostics != "" {
			t.Errorf("%s: init on the unmoved project: exit %d, stdout %q, stderr %q", contract, code, out, diagnostics)
		}
		requireStateExists(t, repo)
		requireExcludeRuleAppended(t, repo, repoBefore)
	})
	if swap.refusal != nil {
		return
	}

	requireStateRefusal(t, contract, code, out, diagnostics,
		"mandala: E_IO: could not establish repository-local ignore for .mandala: detect Git worktree: "+
			"the project directory could not be confirmed: project directory changed while opening\n")
	if probes != 0 {
		t.Errorf("%s: Git was asked %d question(s) about the directory that took the project's name", contract, probes)
	}
	// Nothing was published into either directory, and neither repository's
	// exclude file was touched.
	requireDirEntries(t, contract, filepath.Join(repo, ".mandala"), nil)
	requireNoStateTempFiles(t, contract, filepath.Join(repo, ".mandala"))
	requireAbsent(t, contract, filepath.Join(foreign, ".mandala"))
	requireSameExclude(t, contract, repo, repoBefore)
	requireSameExclude(t, contract, foreign, foreignBefore)
}

// requireSameExclude fails the test when the exclude file of the repository
// at root is no longer what it was when before was read.
func requireSameExclude(t *testing.T, contract, root string, before excludeSnapshot) {
	t.Helper()
	after := readFixtureExclude(t, root)
	switch {
	case after.present != before.present:
		t.Errorf("%s: the exclude file of %s went from present=%t to present=%t", contract, root, before.present, after.present)
	case before.present && !bytes.Equal(after.content, before.content):
		t.Errorf("%s: the exclude file of %s was changed to %q; want %q", contract, root, after.content, before.content)
	}
}

// TestInitRollsBackWhenTheGitEntryBecomesALink keeps the .git entry
// observation of the Git binding no-follow. A link at the .git entry that
// still leads to the repository containing the project is not the plain .git
// entry the repository was bound to: the appended rule is rolled back and
// init refuses, exactly as it does when the entry is gone.
func TestInitRollsBackWhenTheGitEntryBecomesALink(t *testing.T) {
	requireSymlinks(t, t.TempDir())
	root := initFixtureRepository(t, nil)
	excludePath := fixtureExcludePath(t, root)
	before, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, ".git-moved")
	var attempt rebindAttempt
	original := gitExcludeAfterProbe
	t.Cleanup(func() { gitExcludeAfterProbe = original })
	gitExcludeAfterProbe = func() {
		attempt.swaps++
		attempt.err = os.Rename(filepath.Join(root, ".git"), moved)
		if attempt.err == nil {
			attempt.err = os.Symlink(moved, filepath.Join(root, ".git"))
		}
	}
	control := func() error {
		controlRoot := initFixtureRepository(t, nil)
		return os.Rename(filepath.Join(controlRoot, ".git"), controlRoot+".git-moved")
	}

	code, stdout, diagnostics := runTestCommand(root, "init", "goal")

	attempt.requirePerformed(t, gitMetadataBindingContract, control)
	if code != 2 || stdout != "" {
		t.Errorf("%s: init after the .git entry became a link: exit=%d stdout=%q, want exit 2 and empty stdout; stderr=%q",
			gitMetadataBindingContract, code, stdout, diagnostics)
	}
	for _, fragment := range []string{"E_IO", "repository-local ignore", "no longer the repository that contains this project"} {
		if !strings.Contains(diagnostics, fragment) {
			t.Errorf("%s: diagnostics lack %q: %q", gitMetadataBindingContract, fragment, diagnostics)
		}
	}
	if strings.Contains(diagnostics, "rollback skipped") {
		t.Errorf("%s: rollback did not complete through the retained handles: %q", gitMetadataBindingContract, diagnostics)
	}
	if stateFilePresent(root) {
		t.Errorf("%s: init created %s although it refused: stderr=%q", gitMetadataBindingContract, gitStatePath, diagnostics)
	}
	if after, err := os.ReadFile(filepath.Join(moved, "info", "exclude")); err != nil || string(after) != string(before) {
		t.Errorf("exclude file was not restored: %q, %v; want %q", after, err, before)
	}
}
