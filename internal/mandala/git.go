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

// ensureGitLocalExclude keeps .mandala/ out of Git for the project that p
// pins. The repository-local exclude file is changed only when the Git
// directory and the common directory that Git reports are, by identity, the
// nearest .git directory of the project (see bindGitExcludeRepository). For
// every other layout nothing is written, and decideUnverifiedGitLayout
// decides whether init refuses or continues with a notice.
//
// Git runs with the published project path as its working directory. Every
// probe whose answer decides what happens to the project goes through
// gitProbe, which confirms the selected project eagerly around the probe and
// hands the answer on only when both confirmations hold.
func ensureGitLocalExclude(p *project) (gitExcludeNotice, error) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return gitExcludeNotice{}, handleUnavailableGit(p, err)
	}
	inside, runErr := p.gitProbe(gitPath, "rev-parse", "--is-inside-work-tree")
	if err := unconfirmedProject(runErr); err != nil {
		return gitExcludeNotice{}, gitProbeFailure("detect Git worktree", runErr)
	}
	if runErr != nil || inside.exitCode != 0 {
		marker, markerErr := hasGitMarker(p)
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

	tracked, err := p.gitTracksState(gitPath)
	if err != nil {
		return gitExcludeNotice{}, gitProbeFailure("check whether state is tracked", err)
	}
	if tracked {
		return gitExcludeNotice{}, gitExcludeFailure("%s is tracked by Git", gitStatePath)
	}

	ignored, err := p.gitIgnoresDirectory(gitPath)
	if err != nil {
		return gitExcludeNotice{}, gitProbeFailure("check existing ignore rules", err)
	}
	if ignored {
		return gitExcludeNotice{}, nil
	}

	gitDirectory, err := p.gitPathRecord(gitPath, "--absolute-git-dir")
	if err != nil {
		return gitExcludeNotice{}, gitProbeFailure("resolve repository-local exclude", err)
	}
	commonDirectory, err := p.gitPathRecord(gitPath, "--git-common-dir")
	if err != nil {
		return gitExcludeNotice{}, gitProbeFailure("resolve repository-local exclude", err)
	}
	marker, err := findGitMarker(p.proj, p.root)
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
	ignored, err = p.gitIgnoresDirectory(gitPath)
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

// gitUnconfirmed reports a Git probe whose answer was discarded because the
// selected project could not be confirmed around it. The Git phase must not
// consume the answer.
type gitUnconfirmed struct {
	err error
}

func (u *gitUnconfirmed) Error() string { return u.err.Error() }

func (u *gitUnconfirmed) Unwrap() error { return u.err }

// unconfirmedProject returns the cause when err reports a discarded probe,
// and nil otherwise.
func unconfirmedProject(err error) error {
	var unconfirmed *gitUnconfirmed
	if errors.As(err, &unconfirmed) {
		return unconfirmed.err
	}
	return nil
}

// gitProbeFailure reports a Git probe failure under its stage. A probe whose
// answer was discarded says so, naming the cause. Both are classified E_IO,
// like every other failure of the Git phase: the diagnostic keeps the shape
// and the exit code 2 of that phase, and the Git phase changes nothing when
// it fails. A changed boundary that the selection or the state operations
// detect is reported as E_STATE_INVALID instead.
func gitProbeFailure(stage string, err error) error {
	if cause := unconfirmedProject(err); cause != nil {
		return gitExcludeFailure("%s: the project directory could not be confirmed: %v", stage, cause)
	}
	return gitExcludeFailure("%s: %v", stage, err)
}

// gitProbe is the guarded Git probe of the selected project: the one that
// every probe whose answer decides what happens to the project goes through.
// The published project path is observed eagerly right before and right
// after Git runs, and both observations must be the project directory that
// p holds. Only then is the answer returned. Otherwise the answer is
// discarded and the error ends the Git phase.
func (p *project) gitProbe(gitPath string, args ...string) (gitCommandResult, error) {
	if err := p.gitConfirmed(); err != nil {
		return gitCommandResult{}, &gitUnconfirmed{err: err}
	}
	result, err := runGit(gitPath, p.root, args...)
	if err != nil {
		return result, err
	}
	if err := p.gitConfirmed(); err != nil {
		return gitCommandResult{}, &gitUnconfirmed{err: err}
	}
	return result, nil
}

// gitConfirmed observes the published project path eagerly and reports
// whether it still is a plain directory with the identity of the project
// root that p holds. The observation is released before returning.
func (p *project) gitConfirmed() error {
	observation, err := observeDirectory(p.root)
	if err != nil {
		return fmt.Errorf("inspect project directory: %w", err)
	}
	defer observation.close()
	if !isPlainDirectory(observation.info) {
		return errGitProjectChanged
	}
	bound, err := p.proj.Stat(".")
	if err != nil {
		return fmt.Errorf("inspect project directory: %w", err)
	}
	if !os.SameFile(observation.info, bound) {
		return errGitProjectChanged
	}
	return nil
}

// gitPathRecord returns the single complete path record that Git prints for
// the selected project for query. A truncated record, one that lacks its
// final LF, one that holds an interior CR or LF, and one that is empty or
// relative are rejected.
func (p *project) gitPathRecord(gitPath, query string) (string, error) {
	result, err := p.gitProbe(gitPath, "rev-parse", "--path-format=absolute", query)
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
	return initCommandAt(root, false, state, stderr)
}

// initCommandAt is initCommand for a root that may be the working directory
// of the process; see initProjectNoticingAt.
func initCommandAt(root string, bindCWD bool, state State, stderr io.Writer) (string, int, error) {
	return initCommandFor(initialProjectPath{path: root, bindCWD: bindCWD}, state, stderr)
}

func initCommandFor(path initialProjectPath, state State, stderr io.Writer) (string, int, error) {
	var notice gitExcludeNotice
	if err := path.initProjectNoticing(state, initHooks{}, &notice); err != nil {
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

func handleUnavailableGit(p *project, lookupErr error) error {
	marker, err := hasGitMarker(p)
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
// The entry was observed without opening its directory: through a root held
// on a directory that can be read, or by an eager observation of the path of
// a directory that can only be searched. chain holds the directory chain
// that led to it, the project first, so that the binding can be confirmed
// again by pathname before init succeeds.
type gitMarker struct {
	chain    []gitMarkerLevel
	identity os.FileInfo
}

// findGitMarker looks for the nearest .git entry from the pinned project
// upward. The project itself is inspected through proj, which is borrowed
// and stays with the caller. Every ancestor is held while it is inspected,
// as a root when it can be read and by its path when it can only be
// searched, and must still be the directory that the level below was
// reached through. Errors are returned without a stage prefix; the Git
// phase adds it.
func findGitMarker(proj *os.Root, root string) (*gitMarker, error) {
	level := &searchLevel{path: root, root: proj, borrowed: true}
	defer func() { level.release() }()
	chain := []gitMarkerLevel{}
	for {
		identity, err := level.identity()
		if err != nil {
			return nil, err
		}
		chain = append(chain, gitMarkerLevel{path: level.path, identity: identity})
		entry, err := level.entry(".git")
		if err == nil {
			return &gitMarker{chain: chain, identity: entry}, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if filepath.Dir(level.path) == level.path {
			return nil, nil
		}
		parent, err := ancestorIdentity(level)
		if err != nil {
			return nil, err
		}
		level.release()
		level = parent
	}
}

// errGitProjectChanged reports that a directory no longer is the directory
// that was reached one level below.
var errGitProjectChanged = errors.New("project directory changed while opening")

// ancestorIdentity returns the level above the held directory, proving on
// the way that the parent still contains the held directory under the name
// it was reached through. The proof is shared with the project search and
// init: a readable parent is held as a root, a parent that can only be
// searched is observed eagerly. Every failure counts as a change; the cause
// of a failed observation is reported with it.
func ancestorIdentity(level *searchLevel) (*searchLevel, error) {
	parent, err := level.parent("", "")
	if err == nil {
		return parent, nil
	}
	if errors.Is(err, errSelectionChanged) {
		return nil, errGitProjectChanged
	}
	return nil, errors.Join(err, errGitProjectChanged)
}

// confirmed reports whether every directory of the chain still has the
// identity that was recorded when the marker was found, and whether the
// .git entry of the directory holding the marker still is the directory
// that common stands for. Every observation is eager.
func (marker gitMarker) confirmed(common os.FileInfo) bool {
	for _, level := range marker.chain {
		if !observedDirectoryIs(level.path, level.identity) {
			return false
		}
	}
	holder := marker.chain[len(marker.chain)-1]
	return observedEntryIs(filepath.Join(holder.path, ".git"), common)
}

// observedDirectoryIs reports whether the directory at path is, right now, a
// plain directory with the given identity. The observation is eager and is
// released before returning.
func observedDirectoryIs(path string, identity os.FileInfo) bool {
	return observedIs(path, identity, observeDirectory)
}

// observedEntryIs is observedDirectoryIs for an entry that must itself be a
// plain directory, without following a link at the final element.
func observedEntryIs(path string, identity os.FileInfo) bool {
	return observedIs(path, identity, observeEntry)
}

func observedIs(path string, identity os.FileInfo, observe func(string) (*directoryObservation, error)) bool {
	observation, err := observe(path)
	if err != nil {
		return false
	}
	defer observation.close()
	return isPlainDirectory(observation.info) && os.SameFile(observation.info, identity)
}

func hasGitMarker(p *project) (bool, error) {
	marker, err := findGitMarker(p.proj, p.root)
	return marker != nil, err
}

func (p *project) gitTracksState(gitPath string) (bool, error) {
	result, err := p.gitProbe(gitPath, "ls-files", "--error-unmatch", "--", gitStatePathspec)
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

func (p *project) gitIgnoresDirectory(gitPath string) (bool, error) {
	result, err := p.gitProbe(gitPath, "check-ignore", "--no-index", "-q", "--", gitExcludeRule)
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
