// Command release-evidence collects local release-gate evidence for one exact
// candidate commit of github.com/cottondesu/mandala (input to the
// LOCAL_TESTS_VALIDATED gate in docs/RELEASING.md). It runs a fixed, whitelisted
// set of commands only - never an arbitrary shell - and writes manifest.json,
// summary.md, and raw per-command stdout/stderr captures into a new, unique
// output directory outside the source root. Local evidence only: it does not
// assert remote CI, Windows, independent review, or release approval.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const usage = `release-evidence - local release evidence collector (LOCAL_TESTS_VALIDATED input)

Usage:
  go run ./cmd/release-evidence -output DIR -candidate FULLSHA \
      [-expected-go-minor 1.27] [-allow-dirty] [-go PATH]

-output must be a new, never-used directory outside the source root.
See docs/release-evidence-collector.md for the full contract.`

type config struct {
	output        string
	candidate     string
	allowDirty    bool
	goPath        string
	expectedMinor string
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var cfg config
	flags := flag.NewFlagSet("release-evidence", flag.ContinueOnError)
	flags.StringVar(&cfg.output, "output", "", "new, unique output directory outside the source root (required)")
	flags.StringVar(&cfg.candidate, "candidate", "", "expected full git commit SHA of the release candidate (required)")
	flags.BoolVar(&cfg.allowDirty, "allow-dirty", false, "development mode: collect even when the tree is dirty; release status stays BLOCKED and no exact-candidate claim is made")
	flags.StringVar(&cfg.goPath, "go", "go", "path of the Go toolchain to interrogate and use")
	flags.StringVar(&cfg.expectedMinor, "expected-go-minor", "", "required Go minor version, e.g. 1.27; a local PASS verdict requires a match")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "release-evidence: unexpected positional arguments: %q\n", flags.Args())
		flags.Usage()
		return 2
	}
	if cfg.output == "" || cfg.candidate == "" {
		fmt.Fprintln(os.Stderr, "release-evidence: -output and -candidate are required")
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	if err := validateSHA(cfg.candidate); err != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: -candidate: %v\n", err)
		return 2
	}
	// An omitted flag stays a BLOCKED run; a flag given explicitly must parse,
	// empty included. Validate before any git/go command or directory creation.
	expectedMinorSet := false
	flags.Visit(func(f *flag.Flag) { expectedMinorSet = expectedMinorSet || f.Name == "expected-go-minor" })
	expectedMinor := ""
	if expectedMinorSet {
		minor, err := parseExpectedMinor(cfg.expectedMinor)
		if err != nil {
			fmt.Fprintf(os.Stderr, "release-evidence: -expected-go-minor: %v\n", err)
			return 2
		}
		expectedMinor = minor
	}

	// A build that cannot verify the macOS extended ACLs of the output path
	// refuses here: the arguments are validated, and no subprocess has run
	// and nothing has been created yet.
	if errACLVerifierUnavailable != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: %v\n", errACLVerifierUnavailable)
		return 1
	}

	// SIGINT/SIGTERM cancel the context: the running gate command is marked
	// INTERRUPTED and the manifest is persisted. A hard kill leaves the
	// last-persisted RUNNING status in place - never PASS either way.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	probe := &execRunner{ctx: ctx}
	root, err := repoRoot(probe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: %v\n", err)
		return 1
	}
	out, err := createOutputDir(cfg.output, root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: %v\n", err)
		return 1
	}
	defer func() { _ = out.Close() }()

	c := &Collector{
		RepoRoot:      root,
		Output:        out,
		Candidate:     strings.ToLower(cfg.candidate),
		GoPath:        cfg.goPath,
		ExpectedMinor: expectedMinor,
		AllowDirty:    cfg.allowDirty,
		Runner:        &execRunner{ctx: ctx, dir: root},
		Ctx:           ctx,
		StartedUTC:    nowUTC(),
	}
	if err := c.Collect(); err != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: %v\n", err)
		return 1
	}
	m := c.Manifest()
	fmt.Fprintf(os.Stdout, "release-evidence: release_status=%s output=%s\n", m.ReleaseStatus, out.path)
	for _, reason := range m.BlockedReasons {
		fmt.Fprintf(os.Stdout, "  blocked: %s\n", reason)
	}
	switch {
	case m.Interrupted:
		return 130
	case m.ReleaseStatus == StatusPASS:
		return 0
	default:
		return 1
	}
}

func repoRoot(r Runner) (string, error) {
	res := r.Run([]string{"git", "rev-parse", "--show-toplevel"})
	switch {
	case res.LaunchError != "":
		return "", fmt.Errorf("launching git to find the repo root: %s", res.LaunchError)
	case res.ExitCode != 0:
		return "", fmt.Errorf("git rev-parse --show-toplevel failed (exit %d): %s", res.ExitCode, firstLine(res.Stderr))
	}
	root := strings.TrimSpace(string(res.Stdout))
	if root == "" {
		return "", errors.New("git rev-parse --show-toplevel returned an empty root")
	}
	return filepath.Clean(root), nil
}

func validateSHA(s string) error {
	if len(s) != 40 && len(s) != 64 {
		return fmt.Errorf("want a full 40- (or 64-) hex-character SHA, got %d characters", len(s))
	}
	for _, ch := range strings.ToLower(s) {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return errors.New("contains a non-hex character")
		}
	}
	return nil
}
