package mandala

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	gitExcludeRule   = ".mandala/"
	gitStatePath     = ".mandala/state.json"
	gitStatePathspec = ":(icase,literal).mandala/state.json"
)

// Test seam: runGit is the Git command runner of the Git phase.
var runGit = runGitCommand

// Test seam: gitExcludeAfterProbe runs after the last Git probe succeeded
// and before the Git binding is validated again. It is nil in production.
var gitExcludeAfterProbe func()

// gitExcludeNotice is a diagnostic that the Git phase hands to init. It is
// not an error: init completes normally and the command layer prints the
// message to stderr once the state has been published.
type gitExcludeNotice struct {
	message string
}

// ensureGitLocalExclude keeps .mandala/ out of Git for the project that proj
// pins. The repository-local exclude file is changed only when the Git
// directory and the common directory that Git reports are, by identity, the
// nearest .git directory of the project (see bindGitExcludeRepository). For
// every other layout nothing is written, and decideUnverifiedGitLayout
// decides whether init refuses or continues with a notice.
func ensureGitLocalExclude(proj *os.Root, root string) (gitExcludeNotice, error) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return gitExcludeNotice{}, handleUnavailableGit(proj, root, err)
	}
	inside, runErr := runGit(gitPath, root, "rev-parse", "--is-inside-work-tree")
	if runErr != nil || inside.exitCode != 0 {
		marker, markerErr := hasGitMarker(proj, root)
		if markerErr != nil {
			return gitExcludeNotice{}, gitExcludeFailure("inspect Git worktree marker: %v", markerErr)
		}
		if !marker {
			return gitExcludeNotice{}, nil
		}
		if runErr != nil {
			return gitExcludeNotice{}, gitExcludeFailure("detect Git worktree: %v", runErr)
		}
		return gitExcludeNotice{}, gitExcludeFailure("detect Git worktree: %s", gitDiagnostic(inside))
	}
	switch strings.TrimSpace(inside.stdout) {
	case "false":
		return gitExcludeNotice{}, nil
	case "true":
	default:
		return gitExcludeNotice{}, gitExcludeFailure("detect Git worktree: unexpected output")
	}

	tracked, err := gitTracksState(gitPath, root)
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("check whether state is tracked: %v", err)
	}
	if tracked {
		return gitExcludeNotice{}, gitExcludeFailure("%s is tracked by Git", gitStatePath)
	}

	ignored, err := gitIgnoresDirectory(gitPath, root)
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("check existing ignore rules: %v", err)
	}
	if ignored {
		return gitExcludeNotice{}, nil
	}

	gitDirectory, err := gitPathRecord(gitPath, root, "--absolute-git-dir")
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("resolve repository-local exclude: %v", err)
	}
	commonDirectory, err := gitPathRecord(gitPath, root, "--git-common-dir")
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("resolve repository-local exclude: %v", err)
	}
	marker, err := findGitMarker(proj, root)
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("inspect Git worktree marker: %v", err)
	}
	repository, verified, err := bindGitExcludeRepository(marker, gitDirectory, commonDirectory)
	if err != nil {
		return gitExcludeNotice{}, gitExcludeFailure("resolve repository-local exclude: %v", err)
	}
	if !verified {
		return decideUnverifiedGitLayout(commonDirectory)
	}
	defer repository.close()

	change, err := repository.appendRule()
	if err != nil {
		return gitExcludeNotice{}, rollbackGitExclude(&change, "update repository-local exclude", err)
	}
	ignored, err = gitIgnoresDirectory(gitPath, root)
	if err != nil {
		return gitExcludeNotice{}, rollbackGitExclude(&change, "verify repository-local ignore", err)
	}
	if !ignored {
		return gitExcludeNotice{}, rollbackGitExclude(&change, "verify repository-local ignore", fmt.Errorf("%s remains visible to Git", gitExcludeRule))
	}
	if gitExcludeAfterProbe != nil {
		gitExcludeAfterProbe()
	}
	if err := change.validateBinding(); err != nil {
		return gitExcludeNotice{}, rollbackGitExclude(&change, "verify repository-local ignore", err)
	}
	return gitExcludeNotice{}, nil
}

// gitPathRecord returns the single complete path record that Git prints for
// query. A truncated record, one that lacks its final LF, one that holds an
// interior CR or LF, and one that is empty or relative are rejected.
func gitPathRecord(gitPath, root, query string) (string, error) {
	result, err := runGit(gitPath, root, "rev-parse", "--path-format=absolute", query)
	if err != nil {
		return "", err
	}
	if result.exitCode != 0 {
		return "", fmt.Errorf("%s", gitDiagnostic(result))
	}
	path, ok := framedGitPath(result)
	if !ok {
		return "", errors.New("Git returned an invalid path")
	}
	return path, nil
}

// framedGitPath extracts one LF-terminated record from the Git output. One
// trailing CR is tolerated.
func framedGitPath(result gitCommandResult) (string, bool) {
	if result.stdoutTruncated || !strings.HasSuffix(result.stdout, "\n") {
		return "", false
	}
	record := strings.TrimSuffix(strings.TrimSuffix(result.stdout, "\n"), "\r")
	if record == "" || strings.ContainsAny(record, "\r\n") || !filepath.IsAbs(record) {
		return "", false
	}
	return record, true
}

// rollbackGitExclude undoes change and reports cause under stage with the
// baseline diagnostic. A rollback that could not complete is reported, not
// hidden.
func rollbackGitExclude(change *gitExcludeChange, stage string, cause error) error {
	if rollbackErr := change.rollback(); rollbackErr != nil {
		return gitExcludeFailure("%s: %v; rollback skipped: %v", stage, cause, rollbackErr)
	}
	return gitExcludeFailure("%s: %v", stage, cause)
}

// gitExcludeLayoutDecision is what init does for a Git layout that cannot be
// verified as the repository that contains the project.
type gitExcludeLayoutDecision uint8

const (
	// gitExcludeLayoutRefuse fails init before any write.
	gitExcludeLayoutRefuse gitExcludeLayoutDecision = iota
	// gitExcludeLayoutOmit leaves Git metadata untouched, lets init
	// succeed and reports a notice.
	gitExcludeLayoutOmit
)

// gitExcludeLayoutVariant selects the outcome of an unverified Git layout.
// The owner directed the omission variant for v0.5.2, so it is the default:
// init leaves Git metadata untouched, succeeds and reports one notice.
// The owner confirmed the stream of that notice for v0.5.2 (R4, Decision 5):
// it goes to stderr as the single exception to "stderr contains errors";
// the decision function is the only place that produces it. The refusal
// stays selectable here. decideUnverifiedGitLayout is its only reader.
var gitExcludeLayoutVariant = gitExcludeLayoutOmit

// decideUnverifiedGitLayout is the single place that decides what init does
// when the Git metadata directory that Git reported, commonDirectory, could
// not be verified as the repository that contains the project. Neither
// outcome writes to Git metadata.
func decideUnverifiedGitLayout(commonDirectory string) (gitExcludeNotice, error) {
	const layout = "(unsupported or unregistered layout, for example a linked worktree, a separate Git directory, %s, or a symlinked .git entry)"
	if gitExcludeLayoutVariant == gitExcludeLayoutOmit {
		return gitExcludeNotice{message: fmt.Sprintf(
			"mandala: note: Git metadata directory %q cannot be verified as the repository that contains this project "+layout+
				". Mandala did not modify any Git exclude file. Add the line %q to that repository's exclude file yourself to keep .mandala/ out of Git.",
			commonDirectory, "a gitfile-based submodule", gitExcludeRule,
		)}, nil
	}
	return gitExcludeNotice{}, gitExcludeFailure(
		"Git metadata directory %q cannot be verified as the repository that contains this project "+layout+
			". Mandala does not modify its exclude file. To use Mandala here, add the line %q to that repository's exclude file yourself; "+
			"this error no longer occurs once that repository already ignores %q and does not track its state.",
		commonDirectory, "a gitfile-based submodule", gitExcludeRule, gitExcludeRule,
	)
}

// initCommand runs init for the command layer. The Git phase notice, when
// there is one, goes to stderr after the state has been published; stdout
// stays empty and the exit code stays 0. The owner confirmed stderr as the
// stream of this single notice on a successful command (v0.5.2 R4,
// Decision 5), and the notice is best-effort: see writeInitNotice.
func initCommand(root string, state State, stderr io.Writer) (string, int, error) {
	var notice gitExcludeNotice
	if err := initProjectNoticing(root, state, initHooks{}, &notice); err != nil {
		return "", 0, err
	}
	writeInitNotice(stderr, notice)
	return "", 0, nil
}

// writeInitNotice prints the notice of a successful init exactly once. It
// is best-effort (owner Decision 5, finding N-03): the state is already
// published when the notice is written, so a failed or short write to
// stderr does not turn the command into an I/O error and the exit code
// stays 0. Nothing records that the notice was shown, so a later init in
// the same project prints it again (N-04). Substantive I/O failures of init
// itself are returned before this point and keep their diagnostics; the
// result output of other commands is not affected.
func writeInitNotice(stderr io.Writer, notice gitExcludeNotice) {
	if notice.message == "" {
		return
	}
	_, _ = fmt.Fprintf(stderr, "%s\n", notice.message)
}

func handleUnavailableGit(proj *os.Root, root string, lookupErr error) error {
	marker, err := hasGitMarker(proj, root)
	if err != nil {
		return gitExcludeFailure("inspect Git worktree marker: %v", err)
	}
	if marker {
		return gitExcludeFailure("Git executable is unavailable: %v", lookupErr)
	}
	return nil
}

// gitMarkerLevel is one directory of the chain that leads from the pinned
// project up to a Git marker: its pathname and the identity it had when
// the walk reached it.
type gitMarkerLevel struct {
	path     string
	identity os.FileInfo
}

// gitMarker is the nearest .git entry found from the pinned project upward.
// The entry was observed without opening its directory: through the pinned
// project handle for the project itself, by pathname for an ancestor. chain
// holds the directory chain that led to it, the project first, so that the
// binding can be confirmed again by pathname before init succeeds.
type gitMarker struct {
	chain    []gitMarkerLevel
	identity os.FileInfo
}

// findGitMarker looks for the nearest .git entry from the pinned project
// upward. The project itself is inspected through proj. Every ancestor is
// inspected by pathname, which needs search permission only, and must
// still be the directory that the level below was reached through.
// Errors are returned without a stage prefix; the Git phase adds it.
func findGitMarker(proj *os.Root, root string) (*gitMarker, error) {
	project, err := proj.Stat(".")
	if err != nil {
		return nil, err
	}
	chain := []gitMarkerLevel{{path: root, identity: project}}
	entry, entryErr := proj.Lstat(".git")
	for {
		if entryErr == nil {
			return &gitMarker{chain: chain, identity: entry}, nil
		}
		if !errors.Is(entryErr, os.ErrNotExist) {
			return nil, entryErr
		}
		level := chain[len(chain)-1]
		parent := filepath.Dir(level.path)
		if parent == level.path {
			return nil, nil
		}
		identity, err := ancestorIdentity(level.path, level.identity)
		if err != nil {
			return nil, err
		}
		chain = append(chain, gitMarkerLevel{path: parent, identity: identity})
		entry, entryErr = os.Lstat(filepath.Join(parent, ".git"))
	}
}

// errGitProjectChanged reports that a directory no longer is the directory
// that was reached one level below.
var errGitProjectChanged = errors.New("project directory changed while opening")

// ancestorIdentity confirms, by pathname, that path still is the directory
// that child stands for, and returns the identity of its parent.
func ancestorIdentity(path string, child os.FileInfo) (os.FileInfo, error) {
	entry, err := os.Lstat(path)
	if err != nil || !isPlainDirectory(entry) || !os.SameFile(entry, child) {
		return nil, errors.Join(err, errGitProjectChanged)
	}
	return os.Lstat(filepath.Dir(path))
}

// confirmed reports whether every directory of the chain still has the
// identity that was recorded when the marker was found, and whether the
// .git entry of the directory holding the marker still is the directory
// that common stands for.
func (marker gitMarker) confirmed(common os.FileInfo) bool {
	for _, level := range marker.chain {
		entry, err := os.Lstat(level.path)
		if err != nil || !isPlainDirectory(entry) || !os.SameFile(entry, level.identity) {
			return false
		}
	}
	holder := marker.chain[len(marker.chain)-1]
	entry, err := os.Lstat(filepath.Join(holder.path, ".git"))
	return err == nil && isPlainDirectory(entry) && os.SameFile(entry, common)
}

func hasGitMarker(proj *os.Root, root string) (bool, error) {
	marker, err := findGitMarker(proj, root)
	return marker != nil, err
}

func gitTracksState(gitPath, root string) (bool, error) {
	result, err := runGit(gitPath, root, "ls-files", "--error-unmatch", "--", gitStatePathspec)
	if err != nil {
		return false, err
	}
	switch result.exitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("%s", gitDiagnostic(result))
	}
}

func gitIgnoresDirectory(gitPath, root string) (bool, error) {
	result, err := runGit(gitPath, root, "check-ignore", "--no-index", "-q", "--", gitExcludeRule)
	if err != nil {
		return false, err
	}
	switch result.exitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("%s", gitDiagnostic(result))
	}
}

func gitExcludeFailure(format string, args ...any) error {
	return fmt.Errorf("could not establish repository-local ignore for .mandala: "+format, args...)
}
