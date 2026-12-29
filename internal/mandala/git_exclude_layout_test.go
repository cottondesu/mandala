package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The tests in this file cover Git layouts whose metadata cannot be verified
// as the repository that contains the project: linked worktrees, submodules
// with a gitfile, separate Git directories, symlinked .git entries and
// commondir redirects (design section 8, Finding D). init writes nothing to
// such metadata. What init does instead comes from one decision function:
// by default (the omission variant, Variant 2) init succeeds with one notice
// on stderr, whose stream the owner confirmed for v0.5.2 (R4, Decision 5),
// and when the refusal variant is selected init refuses. Every fixture is
// synthetic and lives in t.TempDir(); nothing here uses the network.

// unverifiedLayoutFragment is the stable fragment shared by the refusal and
// the notice.
const unverifiedLayoutFragment = "cannot be verified as the repository that contains this project"

// reportedCommonDirectory is the common directory Git reports for project.
// The refusal and the notice name exactly this path.
func reportedCommonDirectory(t *testing.T, project string) string {
	t.Helper()
	return rawGitOutput(t, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// expectedRefusal is the complete refusal of the refusal variant, written
// out here independently of the production code. It names the same layouts
// as the notice.
func expectedRefusal(reported string) string {
	return "could not establish repository-local ignore for .mandala: Git metadata directory " + strconv.Quote(reported) + " " +
		unverifiedLayoutFragment + " (unsupported or unregistered layout, for example a linked worktree, a separate Git directory, a gitfile-based submodule, " +
		"or a symlinked .git entry). Mandala does not modify its exclude file. To use Mandala here, add the line \".mandala/\" to that repository's " +
		"exclude file yourself; this error no longer occurs once that repository already ignores \".mandala/\" and does not track its state."
}

// expectedOmissionNotice is the complete notice of the omission variant,
// written out here independently of the production code.
func expectedOmissionNotice(reported string) string {
	return "mandala: note: Git metadata directory " + strconv.Quote(reported) + " " + unverifiedLayoutFragment +
		" (unsupported or unregistered layout, for example a linked worktree, a separate Git directory, a gitfile-based submodule, " +
		"or a symlinked .git entry). Mandala did not modify any Git exclude file. Add the line \".mandala/\" to that repository's exclude file " +
		"yourself to keep .mandala/ out of Git."
}

// requireUnverifiedLayoutOutcome asserts what Init returned for a project
// whose Git layout is not verified, for the variant that is selected.
func requireUnverifiedLayoutOutcome(t *testing.T, project string, err error) {
	t.Helper()
	reported := reportedCommonDirectory(t, project)
	if gitExcludeLayoutVariant == gitExcludeLayoutOmit {
		if err != nil {
			t.Fatalf("%s: Init in an unverified Git layout must omit the exclude edit and succeed, got %v", gitMetadataBindingContract, err)
		}
		if !stateFilePresent(project) {
			t.Errorf("%s: Init in an unverified Git layout must create %s", gitMetadataBindingContract, gitStatePath)
		}
		return
	}
	if err == nil {
		t.Fatalf("%s: Init in an unverified Git layout succeeded without refusing; %s present=%t",
			gitMetadataBindingContract, gitStatePath, stateFilePresent(project))
	}
	if !strings.Contains(err.Error(), unverifiedLayoutFragment) || !strings.Contains(err.Error(), strconv.Quote(reported)) {
		t.Errorf("%s: refusal does not name the Git metadata directory %q: %v", gitMetadataBindingContract, reported, err)
	}
	if err.Error() != expectedRefusal(reported) {
		t.Errorf("refusal text changed:\n got %q\nwant %q", err.Error(), expectedRefusal(reported))
	}
	if stateFilePresent(project) {
		t.Errorf("%s: Init created %s although it refused an unverified Git layout", gitMetadataBindingContract, gitStatePath)
	}
}

// requireUnverifiedLayoutCommandOutcome asserts what the CLI returned for a
// project whose Git layout is not verified, for the variant that is selected.
func requireUnverifiedLayoutCommandOutcome(t *testing.T, project string, outcome commandOutcome) {
	t.Helper()
	reported := reportedCommonDirectory(t, project)
	if outcome.stdout != "" {
		t.Errorf("%s: init in an unverified Git layout wrote to stdout: %q", gitMetadataBindingContract, outcome.stdout)
	}
	if gitExcludeLayoutVariant == gitExcludeLayoutOmit {
		if outcome.code != 0 {
			t.Errorf("%s: init in an unverified Git layout under the omission variant: exit=%d, want 0; stderr=%q",
				gitMetadataBindingContract, outcome.code, outcome.diagnostics)
		}
		if outcome.diagnostics != expectedOmissionNotice(reported)+"\n" {
			t.Errorf("%s: notice changed:\n got %q\nwant %q", gitMetadataBindingContract,
				outcome.diagnostics, expectedOmissionNotice(reported)+"\n")
		}
		if !stateFilePresent(project) {
			t.Errorf("%s: init under the omission variant did not create %s", gitMetadataBindingContract, gitStatePath)
		}
		return
	}
	if outcome.code != 2 {
		t.Errorf("%s: init in an unverified Git layout: exit=%d, want 2; stderr=%q",
			gitMetadataBindingContract, outcome.code, outcome.diagnostics)
	}
	if want := "mandala: E_IO: " + expectedRefusal(reported) + "\n"; outcome.diagnostics != want {
		t.Errorf("%s: diagnostics changed:\n got %q\nwant %q", gitMetadataBindingContract, outcome.diagnostics, want)
	}
	if stateFilePresent(project) {
		t.Errorf("%s: init created %s although it refused an unverified Git layout", gitMetadataBindingContract, gitStatePath)
	}
}

// selectGitExcludeLayoutVariant selects the outcome of an unverified Git
// layout for one test and restores the default afterwards. The variable is
// package state, so a test that calls this must not run in parallel.
func selectGitExcludeLayoutVariant(t *testing.T, decision gitExcludeLayoutDecision) {
	t.Helper()
	original := gitExcludeLayoutVariant
	gitExcludeLayoutVariant = decision
	t.Cleanup(func() { gitExcludeLayoutVariant = original })
}

// retainFixtureRepository binds a fixture repository the way init does and
// hands out the retained handles, for tests that exercise the exclude update
// below the Git phase. The handles are closed when the test ends.
func retainFixtureRepository(t *testing.T, root string) *gitExcludeRepository {
	t.Helper()
	p, err := selectCandidateProject(root)
	if err != nil {
		t.Fatalf("open fixture project %s: %v", root, err)
	}
	t.Cleanup(func() { p.Close() })
	marker, err := findGitMarker(p.proj, p.root)
	if err != nil {
		t.Fatalf("find Git marker of %s: %v", root, err)
	}
	gitPath := requireGit(t)
	gitDirectory, err := p.gitPathRecord(gitPath, "--absolute-git-dir")
	if err != nil {
		t.Fatalf("resolve Git directory of %s: %v", root, err)
	}
	commonDirectory, err := p.gitPathRecord(gitPath, "--git-common-dir")
	if err != nil {
		t.Fatalf("resolve common directory of %s: %v", root, err)
	}
	repository, verified, err := bindGitExcludeRepository(marker, gitDirectory, commonDirectory)
	if err != nil || !verified {
		t.Fatalf("fixture repository %s is not a verified Git layout: verified=%t err=%v", root, verified, err)
	}
	t.Cleanup(func() { repository.close() })
	return repository
}

// commitFixtureFile commits one file with plumbing commands only.
func commitFixtureFile(t *testing.T, root, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
		t.Fatalf("write %s in %s: %v", name, root, err)
	}
	blob := runFixtureGit(t, root, nil, "hash-object", "-w", "--", name)
	tree := runFixtureGit(t, root, []byte(fmt.Sprintf("100644 blob %s\t%s\n", blob, name)), "mktree")
	commit := runFixtureGit(t, root, []byte("fixture\n"), "commit-tree", tree)
	runFixtureGit(t, root, nil, "update-ref", "HEAD", commit)
	return commit
}

// unverifiedLayout is a project whose Git metadata directory cannot be
// verified as the repository that contains the project.
type unverifiedLayout struct {
	project string // the directory init runs in
	gitDir  string // the common directory Git reports for the project
}

// unverifiedLayoutCase builds one unverified layout.
type unverifiedLayoutCase struct {
	name  string
	build func(t *testing.T) unverifiedLayout
}

func gitdirFileLayout(prepare func(t *testing.T, gitDir string), relative bool) func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		gitDir := newVictimRepository(t, prepare)
		project := writeGitdirPointer(t, t.TempDir(), gitDir, relative)
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

// commondirFileLayout builds a project with a real ".git" directory that
// holds nothing but a HEAD and a commondir file naming the victim.
func commondirFileLayout(relative bool) func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		gitDir := newVictimRepository(t, writeVictimExclude)
		project := t.TempDir()
		fakeGitDir := filepath.Join(project, ".git")
		if err := os.Mkdir(fakeGitDir, 0700); err != nil {
			t.Fatalf("%s: create in-tree .git directory: %v", gitMetadataBindingContract, err)
		}
		writeFixtureFile(t, filepath.Join(fakeGitDir, "HEAD"), "ref: refs/heads/main\n")
		target := filepath.ToSlash(gitDir)
		if relative {
			var err error
			if target, err = filepath.Rel(fakeGitDir, gitDir); err != nil {
				t.Fatalf("%s: compute relative commondir pointer: %v", gitMetadataBindingContract, err)
			}
			target = filepath.ToSlash(target)
		}
		writeFixtureFile(t, filepath.Join(fakeGitDir, "commondir"), target+"\n")
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

func symlinkedGitEntryLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		gitDir := newVictimRepository(t, writeVictimExclude)
		project := t.TempDir()
		if err := os.Symlink(gitDir, filepath.Join(project, ".git")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

func foreignWorktreeGitdirLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		owner := initFixtureRepository(t, map[string]string{"keep.txt": "owner\n"})
		linked := filepath.Join(t.TempDir(), "linked")
		runFixtureGit(t, owner, nil, "worktree", "add", "--quiet", "--detach", linked, "HEAD")
		gitDir := filepath.Join(owner, ".git")
		writeVictimExclude(t, gitDir)
		foreignGitDir := runFixtureGit(t, linked, nil, "rev-parse", "--absolute-git-dir")
		backLink, err := os.ReadFile(filepath.Join(foreignGitDir, "gitdir"))
		if err != nil {
			t.Fatalf("read back-link of the linked worktree Git directory: %v", err)
		}
		t.Logf("linked worktree Git directory %s is registered to %q",
			foreignGitDir, strings.TrimSpace(string(backLink)))
		project := writeGitdirPointer(t, t.TempDir(), foreignGitDir, false)
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

func linkedWorktreeLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		main := initFixtureRepository(t, nil)
		project := filepath.Join(t.TempDir(), "linked")
		runFixtureGit(t, main, nil, "worktree", "add", "--quiet", "--detach", project, "HEAD")
		gitDir := filepath.Join(main, ".git")
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

func nestedLinkedWorktreeLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		layout := linkedWorktreeLayout()(t)
		project := filepath.Join(layout.project, "packages", "project")
		if err := os.MkdirAll(project, 0700); err != nil {
			t.Fatalf("create project nested inside the linked worktree: %v", err)
		}
		requireGitRedirectsTo(t, project, layout.gitDir)
		return unverifiedLayout{project: project, gitDir: layout.gitDir}
	}
}

// gitfileSubmoduleLayout builds a submodule whose ".git" is a gitfile that
// points into .git/modules of the superproject, the layout Git creates.
func gitfileSubmoduleLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		super := initFixtureRepository(t, nil)
		source := initFixtureRepository(t, map[string]string{"module.txt": "module\n"})
		runFixtureGit(t, super, nil, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", filepath.ToSlash(source), "module")
		project := filepath.Join(super, "module")
		entry, err := os.Lstat(filepath.Join(project, ".git"))
		if err != nil || !entry.Mode().IsRegular() {
			t.Fatalf("submodule .git is not a gitfile: %v %v", entry, err)
		}
		// Git keeps the metadata of such a submodule in .git/modules of the
		// superproject and reports that directory as the common directory.
		gitDir := runFixtureGit(t, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if !sameDirectory(gitDir, filepath.Join(super, ".git", "modules", "module")) {
			t.Fatalf("submodule metadata is not at .git/modules/module of the superproject: %s", gitDir)
		}
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

func separateGitDirectoryLayout() func(t *testing.T) unverifiedLayout {
	return func(t *testing.T) unverifiedLayout {
		base := t.TempDir()
		project := filepath.Join(base, "project")
		gitDir := filepath.Join(base, "repository.git")
		runFixtureGit(t, base, nil, "-c", "init.defaultBranch=main", "init", "--quiet", "--separate-git-dir", gitDir, project)
		requireGitRedirectsTo(t, project, gitDir)
		return unverifiedLayout{project: project, gitDir: gitDir}
	}
}

// attackLayouts are the layouts that lead Git to the metadata of a
// repository that has nothing to do with the project.
func attackLayouts() []unverifiedLayoutCase {
	return []unverifiedLayoutCase{
		{name: "gitdir file", build: gitdirFileLayout(writeVictimExclude, false)},
		{name: "relative gitdir file", build: gitdirFileLayout(removeVictimExclude, true)},
		{name: "commondir file", build: commondirFileLayout(false)},
		{name: "relative commondir file", build: commondirFileLayout(true)},
		{name: "symlinked .git entry", build: symlinkedGitEntryLayout()},
		{name: "foreign linked worktree gitdir", build: foreignWorktreeGitdirLayout()},
	}
}

// specialLayouts are legitimate Git layouts whose metadata lies outside the
// project tree or behind a gitfile. init cannot verify them either.
func specialLayouts() []unverifiedLayoutCase {
	return []unverifiedLayoutCase{
		{name: "linked worktree", build: linkedWorktreeLayout()},
		{name: "project nested inside a linked worktree", build: nestedLinkedWorktreeLayout()},
		{name: "gitfile-based submodule", build: gitfileSubmoduleLayout()},
		{name: "separate Git directory", build: separateGitDirectoryLayout()},
	}
}

// runUntrustedInit builds an unverified layout, runs Init in it and asserts
// the selected outcome. The Git metadata is snapshot before Init and checked
// in a cleanup, so the contract is also checked when an earlier step fails.
func runUntrustedInit(t *testing.T, build func(t *testing.T) unverifiedLayout) unverifiedLayout {
	t.Helper()
	layout := build(t)
	before := snapshotForeignRepository(t, layout.gitDir)
	t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })
	state := newTestState(t)
	err := withinGitBindingTimeout(t, "Init", func() error { return Init(layout.project, state) })
	requireUnverifiedLayoutOutcome(t, layout.project, err)
	return layout
}

// runUnverifiedLayoutCommand builds an unverified layout, runs "mandala
// init" in it and asserts the selected outcome, with the same snapshot
// guard as runUntrustedInit.
func runUnverifiedLayoutCommand(t *testing.T, build func(t *testing.T) unverifiedLayout) (unverifiedLayout, commandOutcome) {
	t.Helper()
	layout := build(t)
	before := snapshotForeignRepository(t, layout.gitDir)
	t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })
	outcome := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
		code, stdout, diagnostics := runTestCommand(layout.project, "init", "goal")
		return commandOutcome{code: code, stdout: stdout, diagnostics: diagnostics}
	})
	requireUnverifiedLayoutCommandOutcome(t, layout.project, outcome)
	return layout, outcome
}

// TestInitUnverifiedGitLayoutNoticesByDefault fixes the default decision:
// init omits the exclude edit and reports one notice instead of refusing.
// The stream of that notice is stderr (owner Decision 5); the command layer
// is covered by TestInitUnverifiedGitLayoutNoticesThroughCommandByDefault,
// so this test pins the decision and the text only.
func TestInitUnverifiedGitLayoutNoticesByDefault(t *testing.T) {
	if gitExcludeLayoutVariant != gitExcludeLayoutOmit {
		t.Fatalf("default decision for an unverified Git layout = %d, want the omission with a notice (%d)",
			gitExcludeLayoutVariant, gitExcludeLayoutOmit)
	}
	reported := filepath.Join(t.TempDir(), ".git")

	notice, err := decideUnverifiedGitLayout(reported)

	if err != nil {
		t.Fatalf("default decision refused: %v", err)
	}
	if notice.message != expectedOmissionNotice(reported) {
		t.Fatalf("default notice:\n got %q\nwant %q", notice.message, expectedOmissionNotice(reported))
	}
	if !strings.Contains(notice.message, unverifiedLayoutFragment) {
		t.Errorf("notice lacks the stable fragment %q", unverifiedLayoutFragment)
	}
}

// TestInitUnverifiedGitLayoutRefusesUnderRefusalVariant keeps the refusal
// selectable through the decision function, with the same layout list as the
// notice: both name "a gitfile-based submodule", neither says "a submodule".
func TestInitUnverifiedGitLayoutRefusesUnderRefusalVariant(t *testing.T) {
	selectGitExcludeLayoutVariant(t, gitExcludeLayoutRefuse)
	reported := filepath.Join(t.TempDir(), ".git")

	notice, err := decideUnverifiedGitLayout(reported)

	if err == nil || err.Error() != expectedRefusal(reported) {
		t.Fatalf("refusal variant:\n got %v\nwant %s", err, expectedRefusal(reported))
	}
	if notice.message != "" {
		t.Errorf("refusal variant also produced a notice: %q", notice.message)
	}
	if !strings.Contains(err.Error(), unverifiedLayoutFragment) {
		t.Errorf("refusal lacks the stable fragment %q", unverifiedLayoutFragment)
	}
	if !strings.Contains(err.Error(), "a gitfile-based submodule") || strings.Contains(err.Error(), ", a submodule,") {
		t.Errorf("refusal does not name a gitfile-based submodule: %q", err.Error())
	}
}

// TestInitUnverifiedGitLayoutNoticesThroughCommandByDefault runs the CLI in
// a linked worktree without selecting anything: under the default decision
// init exits 0, keeps stdout empty, prints the notice to stderr once and
// creates the state.
func TestInitUnverifiedGitLayoutNoticesThroughCommandByDefault(t *testing.T) {
	requireGit(t)
	layout := linkedWorktreeLayout()(t)
	before := snapshotForeignRepository(t, layout.gitDir)
	t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })
	reported := reportedCommonDirectory(t, layout.project)

	outcome := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
		code, stdout, diagnostics := runTestCommand(layout.project, "init", "goal")
		return commandOutcome{code: code, stdout: stdout, diagnostics: diagnostics}
	})

	if gitExcludeLayoutVariant != gitExcludeLayoutOmit {
		t.Fatalf("default decision changed to %d before the command ran", gitExcludeLayoutVariant)
	}
	if outcome.code != 0 || outcome.stdout != "" {
		t.Fatalf("init in a linked worktree by default: exit=%d stdout=%q stderr=%q, want exit 0 and empty stdout",
			outcome.code, outcome.stdout, outcome.diagnostics)
	}
	if outcome.diagnostics != expectedOmissionNotice(reported)+"\n" {
		t.Errorf("default notice changed:\n got %q\nwant %q", outcome.diagnostics, expectedOmissionNotice(reported)+"\n")
	}
	requireStateExists(t, layout.project)
}

func TestInitUnverifiedGitLayoutNoticesUnderOmissionVariant(t *testing.T) {
	selectGitExcludeLayoutVariant(t, gitExcludeLayoutOmit)
	reported := filepath.Join(t.TempDir(), ".git")

	notice, err := decideUnverifiedGitLayout(reported)

	if err != nil {
		t.Fatalf("omission variant refused: %v", err)
	}
	if notice.message != expectedOmissionNotice(reported) {
		t.Errorf("notice text changed:\n got %q\nwant %q", notice.message, expectedOmissionNotice(reported))
	}
	if !strings.Contains(notice.message, unverifiedLayoutFragment) {
		t.Errorf("notice lacks the stable fragment %q", unverifiedLayoutFragment)
	}
}

// TestInitUnverifiedGitLayoutsProduceDecisionWithoutWritingGitMetadata
// covers the special layouts and the relative commondir redirect: init
// neither writes to the metadata it cannot verify nor creates the state
// directory when it refuses.
func TestInitUnverifiedGitLayoutsProduceDecisionWithoutWritingGitMetadata(t *testing.T) {
	requireGit(t)
	layouts := append(specialLayouts(), unverifiedLayoutCase{name: "relative commondir file", build: commondirFileLayout(true)})
	for _, layout := range layouts {
		t.Run(layout.name, func(t *testing.T) {
			runUntrustedInit(t, layout.build)
		})
	}
}

// TestInitUnverifiedGitLayoutIsOmittedWithNoticeUnderVariant2 selects the
// omission variant and runs every unverified layout through the CLI: init
// exits 0, stdout stays empty, one notice goes to stderr, the state is
// created, and no Git metadata changes.
func TestInitUnverifiedGitLayoutIsOmittedWithNoticeUnderVariant2(t *testing.T) {
	requireGit(t)
	layouts := append(attackLayouts(), specialLayouts()...)
	for _, layout := range layouts {
		t.Run(layout.name, func(t *testing.T) {
			selectGitExcludeLayoutVariant(t, gitExcludeLayoutOmit)
			built, _ := runUnverifiedLayoutCommand(t, layout.build)

			// A second init in the same project is an ordinary refusal and
			// does not repeat the notice.
			second := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
				code, stdout, diagnostics := runTestCommand(built.project, "init", "goal")
				return commandOutcome{code: code, stdout: stdout, diagnostics: diagnostics}
			})
			if second.code != 2 || second.stdout != "" {
				t.Errorf("%s: second init: exit=%d stdout=%q stderr=%q, want exit 2 and empty stdout",
					gitMetadataBindingContract, second.code, second.stdout, second.diagnostics)
			}
			if !strings.Contains(second.diagnostics, "state.json already exists") || strings.Contains(second.diagnostics, "mandala: note:") {
				t.Errorf("%s: second init must report the existing state without a notice, got %q",
					gitMetadataBindingContract, second.diagnostics)
			}
		})
	}
}

// addManualExcludeRule adds the ignore rule by hand to the exclude file of
// gitDir, the way the refusal and the notice tell the operator to.
func addManualExcludeRule(t *testing.T, gitDir string) []byte {
	t.Helper()
	infoDirectory := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(infoDirectory, 0700); err != nil {
		t.Fatalf("%s: create info directory %s: %v", gitMetadataBindingContract, infoDirectory, err)
	}
	excludePath := filepath.Join(infoDirectory, "exclude")
	content, err := os.ReadFile(excludePath)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		content = []byte("# managed by hand\n")
	default:
		t.Fatalf("%s: read %s: %v", gitMetadataBindingContract, excludePath, err)
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		content = append(content, '\n')
	}
	content = append(content, gitExcludeRule...)
	content = append(content, '\n')
	if err := os.WriteFile(excludePath, content, 0600); err != nil {
		t.Fatalf("%s: write %s: %v", gitMetadataBindingContract, excludePath, err)
	}
	return content
}

// TestInitManualExcludeRuleWorkaround shows the way out of an unverified
// layout: once the repository's exclude file holds the rule, init succeeds
// silently under either variant and changes nothing.
func TestInitManualExcludeRuleWorkaround(t *testing.T) {
	requireGit(t)
	layouts := []unverifiedLayoutCase{
		{name: "gitdir file", build: gitdirFileLayout(writeVictimExclude, false)},
		{name: "linked worktree", build: linkedWorktreeLayout()},
	}
	variants := []struct {
		name     string
		decision gitExcludeLayoutDecision
	}{
		{name: "refusal", decision: gitExcludeLayoutRefuse},
		{name: "omission", decision: gitExcludeLayoutOmit},
	}
	for _, variant := range variants {
		for _, layout := range layouts {
			t.Run(variant.name+"/"+layout.name, func(t *testing.T) {
				selectGitExcludeLayoutVariant(t, variant.decision)
				built := layout.build(t)
				manual := addManualExcludeRule(t, built.gitDir)
				before := snapshotForeignRepository(t, built.gitDir)
				t.Cleanup(func() { assertForeignRepositoryUntouched(t, before) })

				outcome := withinGitBindingTimeout(t, "mandala init", func() commandOutcome {
					code, stdout, diagnostics := runTestCommand(built.project, "init", "goal")
					return commandOutcome{code: code, stdout: stdout, diagnostics: diagnostics}
				})

				if outcome.code != 0 || outcome.stdout != "" || outcome.diagnostics != "" {
					t.Fatalf("%s: init after the manual exclude rule: exit=%d stdout=%q stderr=%q, want exit 0 and no output",
						gitMetadataBindingContract, outcome.code, outcome.stdout, outcome.diagnostics)
				}
				if !stateFilePresent(built.project) {
					t.Errorf("%s: init after the manual exclude rule did not create %s", gitMetadataBindingContract, gitStatePath)
				}
				if after, err := os.ReadFile(filepath.Join(built.gitDir, "info", "exclude")); err != nil || string(after) != string(manual) {
					t.Errorf("%s: exclude file changed by init: %q, want %q (%v)", gitMetadataBindingContract, after, manual, err)
				}
			})
		}
	}
}

// TestInitRefusesTruncatedGitRecords interposes on the two path records of
// the Git phase. A record that is flagged as truncated, lacks its final LF,
// holds more than one record, an interior CR or LF, or is empty or relative
// is refused before anything is written. One trailing CR is accepted.
func TestInitRefusesTruncatedGitRecords(t *testing.T) {
	requireGit(t)
	original := runGit
	t.Cleanup(func() { runGit = original })

	const (
		absoluteGitDir = "--absolute-git-dir"
		commonDir      = "--git-common-dir"
	)
	withoutLF := func(record string) string { return strings.TrimSuffix(record, "\n") }
	withOneCR := func(record string) string { return withoutLF(record) + "\r\n" }
	tests := []struct {
		name      string
		query     string
		truncated bool
		rewrite   func(record string) string
		accepted  bool
	}{
		{name: "absolute Git directory flagged as truncated", query: absoluteGitDir, truncated: true},
		{name: "common directory flagged as truncated", query: commonDir, truncated: true},
		{name: "absolute Git directory without final LF", query: absoluteGitDir, rewrite: withoutLF},
		{name: "common directory without final LF", query: commonDir, rewrite: withoutLF},
		{name: "two records", query: commonDir, rewrite: func(record string) string { return record + record }},
		{name: "interior CR", query: commonDir, rewrite: func(record string) string {
			directory, base := filepath.Split(withoutLF(record))
			return directory + "\r" + base + "\n"
		}},
		{name: "two trailing CRs", query: commonDir, rewrite: func(record string) string { return withoutLF(record) + "\r\r\n" }},
		{name: "relative record", query: commonDir, rewrite: func(string) string { return ".git\n" }},
		{name: "empty record", query: commonDir, rewrite: func(string) string { return "\n" }},
		{name: "absolute Git directory with one trailing CR", query: absoluteGitDir, rewrite: withOneCR, accepted: true},
		{name: "common directory with one trailing CR", query: commonDir, rewrite: withOneCR, accepted: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			// An empty template leaves no info directory: a write would show.
			runFixtureGit(t, root, nil, "init", "--quiet", "--template=")
			record := rawGitOutput(t, root, nil, "rev-parse", "--path-format=absolute", test.query) + "\n"
			runGit = func(path, directory string, args ...string) (gitCommandResult, error) {
				result, err := original(path, directory, args...)
				if err != nil || len(args) != 3 || args[0] != "rev-parse" || args[1] != "--path-format=absolute" || args[2] != test.query {
					return result, err
				}
				if test.rewrite != nil {
					result.stdout = test.rewrite(record)
				}
				result.stdoutTruncated = test.truncated
				return result, nil
			}
			state := newTestState(t)

			err := Init(root, state)

			content, readErr := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
			if test.accepted {
				if err != nil {
					t.Fatalf("Init refused a complete record with one trailing CR: %v", err)
				}
				requireStateExists(t, root)
				if readErr != nil || string(content) != gitExcludeRule+"\n" {
					t.Errorf("exclude file = %q, %v; want %q", content, readErr, gitExcludeRule+"\n")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "repository-local ignore") || !strings.Contains(err.Error(), "Git returned an invalid path") {
				t.Fatalf("Init did not refuse an incomplete Git record: %v", err)
			}
			if stateFilePresent(root) {
				t.Errorf("Init created %s although it refused an incomplete Git record", gitStatePath)
			}
			if readErr == nil {
				t.Errorf("Init wrote the exclude file although it refused an incomplete Git record: %q", content)
			}
			if _, statErr := os.Lstat(filepath.Join(root, ".git", "info")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("Init created an info directory although it refused an incomplete Git record: %v", statErr)
			}
		})
	}
}

func TestInitRefusesHardLinkedExcludeFile(t *testing.T) {
	root := initFixtureRepository(t, nil)
	excludePath := fixtureExcludePath(t, root)
	before, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "exclude-alias")
	if err := os.Link(excludePath, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}

	err = Init(root, newTestState(t))

	if err == nil || !strings.Contains(err.Error(), "repository-local ignore") || !strings.Contains(err.Error(), "more than one link") {
		t.Fatalf("Init did not refuse an exclude file with more than one link: %v", err)
	}
	if stateFilePresent(root) {
		t.Errorf("Init created %s although it refused a hard-linked exclude file", gitStatePath)
	}
	for _, path := range []string{excludePath, alias} {
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Errorf("exclude file %s changed: %q, %v; want %q", path, after, err, before)
		}
	}
}

// TestGitExcludeRefusesSecondLinkBeforeAppend checks the guard below the Git
// phase: the update refuses before appending, and the rollback has nothing
// to undo.
func TestGitExcludeRefusesSecondLinkBeforeAppend(t *testing.T) {
	root := initFixtureRepository(t, nil)
	excludePath := fixtureExcludePath(t, root)
	before, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(excludePath, filepath.Join(t.TempDir(), "exclude-alias")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	repository := retainFixtureRepository(t, root)

	change, err := repository.appendRule()

	if err == nil || !strings.Contains(err.Error(), "more than one link") {
		t.Fatalf("append to an exclude file with more than one link: %v", err)
	}
	if err := change.rollback(); err != nil {
		t.Errorf("rollback after a refused append: %v", err)
	}
	if after, err := os.ReadFile(excludePath); err != nil || string(after) != string(before) {
		t.Errorf("exclude file changed: %q, %v; want %q", after, err, before)
	}
}

func TestGitExcludeRollbackRemovesOnlyNewEmptyExclude(t *testing.T) {
	for _, created := range []bool{true, false} {
		t.Run(fmt.Sprintf("created=%t", created), func(t *testing.T) {
			root := initFixtureRepository(t, nil)
			path := fixtureExcludePath(t, root)
			repository := retainFixtureRepository(t, root)
			if err := repository.openInfo(false); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			file, err := repository.info.OpenFile("exclude", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			identity, err := file.Stat()
			closeErr := file.Close()
			if err := errors.Join(err, closeErr); err != nil {
				t.Fatal(err)
			}
			change := gitExcludeChange{repository: repository, identity: identity, created: created}
			if err := change.rollback(); err != nil {
				t.Fatal(err)
			}
			after, err := repository.info.Lstat("exclude")
			if created {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("new empty exclude survived rollback: %v", err)
				}
			} else if err != nil || !os.SameFile(identity, after) || after.Size() != 0 {
				t.Fatalf("pre-existing empty exclude changed: %v", err)
			}
		})
	}
}

// TestInitRollsBackWhenGitBindingChangesAfterVerification moves the Git
// directory after the last Git probe succeeded. init must notice through its
// retained handles, roll back through them and fail.
func TestInitRollsBackWhenGitBindingChangesAfterVerification(t *testing.T) {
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
	}
	control := func() error {
		controlRoot := initFixtureRepository(t, nil)
		return os.Rename(filepath.Join(controlRoot, ".git"), controlRoot+".git-moved")
	}

	code, stdout, diagnostics := runTestCommand(root, "init", "goal")

	attempt.requirePerformed(t, gitMetadataBindingContract, control)
	if code != 2 || stdout != "" {
		t.Errorf("%s: init after the Git directory moved: exit=%d stdout=%q, want exit 2 and empty stdout; stderr=%q",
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
