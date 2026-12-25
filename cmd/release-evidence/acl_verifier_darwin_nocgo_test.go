//go:build darwin && !cgo

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// validRequestRefusal: in this build the command refuses a valid request
// before it looks for git.
func validRequestRefusal() string {
	return errACLVerifierUnavailable.Error()
}

// aclVerifierDiagnostic is the complete output of the command for a valid
// collection request in this build: one line. It states the limitation and
// that nothing was written. It names no rebuild: no build has a macOS ACL
// verifier in this revision, so a rebuild with cgo would not supply the
// missing check.
const aclVerifierDiagnostic = "release-evidence: cannot verify macOS extended ACLs in this build; this build refuses before creating any output, so no evidence was written; no macOS ACL verifier exists in any build until an owner-approved cgo/SDK bridge exists\n"

// fakeGitEnv returns the environment of this process with a PATH that holds
// nothing but a git script. The script leaves a file at marker when it runs,
// so a git subprocess of the collector cannot go unnoticed.
func fakeGitEnv(t *testing.T, base string) (env []string, marker string) {
	t.Helper()
	bin := reproDir(t, base, "bin")
	marker = filepath.Join(base, "git-was-run")
	script := "#!/bin/sh\nprintf ran > \"$ACL_TEST_MARKER\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env = make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	return append(env, "PATH="+bin, "ACL_TEST_MARKER="+marker), marker
}

// TestACLVerifierUnavailableCLI exercises the refusal of the real command in
// this build, separately from the tests of the other builds: a valid
// collection request ends with exit code 1 and one diagnostic on stderr,
// with nothing on stdout, no subprocess, and no output directory.
func TestACLVerifierUnavailableCLI(t *testing.T) {
	base := reproResolvedTempDir(t)
	env, marker := fakeGitEnv(t, base)
	repo := reproDir(t, base, "source-root")
	parent := reproDir(t, base, "parent")
	outPath := filepath.Join(parent, "evidence")
	before := reproSnapshot(t, base)

	exit, stdout, stderr := reproRunHelper(t, "^TestCLIArguments$", "release-evidence-cli-helper", repo, env,
		"-output", outPath, "-candidate", strings.Repeat("a", 40),
		"-expected-go-minor", "1.27", "-allow-dirty", "-go", filepath.Join(base, "missing-go"))
	t.Logf("exit=%d stdout=%q stderr=%q", exit, stdout, stderr)
	const contract = "release-evidence contract guard: a build that cannot verify the macOS extended ACLs collects nothing"
	if exit != 1 {
		t.Errorf("%s: exit = %d, want 1", contract, exit)
	}
	if stdout != "" {
		t.Errorf("%s: stdout = %q, want empty", contract, stdout)
	}
	if stderr != aclVerifierDiagnostic {
		t.Errorf("%s: stderr = %q, want exactly %q", contract, stderr, aclVerifierDiagnostic)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: a subprocess ran although the request was refused: marker %s (%v)", contract, marker, err)
	}
	reproAssertUntouched(t, base, before, contract)
	if _, err := os.Lstat(outPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: the output directory was created: %v", contract, err)
	}
}

// TestACLVerifierUnavailableAfterValidation: argument and version handling
// stay available, and an invalid request is still a usage error. The refusal
// must not answer a request that argument validation rejects first.
func TestACLVerifierUnavailableAfterValidation(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantExit int
		wantText string
	}{
		{"flags missing", nil, 2, "-output and -candidate are required"},
		{"positional argument", []string{"unexpected"}, 2, "unexpected positional arguments"},
		{"candidate is not a SHA", []string{"-candidate", "not-a-sha"}, 2, "-candidate:"},
		{"expected minor does not parse", []string{"-candidate", strings.Repeat("a", 40), "-expected-go-minor", "1.27.invalid"}, 2, `"1.27.invalid"`},
		{"help", []string{"--help"}, 0, "Usage:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := reproResolvedTempDir(t)
			env, marker := fakeGitEnv(t, base)
			outPath := filepath.Join(reproDir(t, base, "parent"), "evidence")
			before := reproSnapshot(t, base)
			args := append([]string{"-output", outPath}, tc.args...)
			exit, stdout, stderr := reproRunHelper(t, "^TestCLIArguments$", "release-evidence-cli-helper", base, env, args...)
			t.Logf("exit=%d stdout=%q stderr=%q", exit, stdout, stderr)
			if exit != tc.wantExit {
				t.Errorf("exit = %d, want %d", exit, tc.wantExit)
			}
			if !strings.Contains(stderr, tc.wantText) {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantText)
			}
			if strings.Contains(stderr, errACLVerifierUnavailable.Error()) {
				t.Errorf("stderr = %q: the verifier refusal answered before argument validation", stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a subprocess ran: marker %s (%v)", marker, err)
			}
			reproAssertUntouched(t, base, before, "argument handling creates nothing")
		})
	}
}

// TestACLVerifierUnavailableRefusesDirectSetup: the output setup refuses a
// direct call the same way, before it looks at any path. The error is
// returned as it is, no directory is created, and no hook runs.
func TestACLVerifierUnavailableRefusesDirectSetup(t *testing.T) {
	base := reproResolvedTempDir(t)
	repo := reproDir(t, base, "source-root")
	parent := reproDir(t, base, "parent")
	outPath := filepath.Join(parent, "evidence")
	before := reproSnapshot(t, base)
	calls := 0
	hooks := outputSetupHooks{
		beforeParentWalk: func(string) error { calls++; return nil },
		afterMkdir:       func(*os.Root, string) error { calls++; return nil },
	}
	cases := []struct {
		name  string
		setup func() (*outputDir, error)
	}{
		{"createOutputDir", func() (*outputDir, error) { return createOutputDir(outPath, repo) }},
		{"establishOutputDir with hooks", func() (*outputDir, error) { return establishOutputDir(outPath, repo, hooks) }},
		{"the output parent is missing", func() (*outputDir, error) {
			return createOutputDir(filepath.Join(base, "missing", "evidence"), repo)
		}},
		{"the output is inside the source root", func() (*outputDir, error) {
			return establishOutputDir(filepath.Join(repo, "evidence"), repo, hooks)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.setup()
			if out != nil {
				t.Errorf("the refused setup returned an output directory")
			}
			if !errors.Is(err, errACLVerifierUnavailable) {
				t.Errorf("refusal = %v, want the unavailable verifier", err)
			}
		})
	}
	if calls != 0 {
		t.Errorf("the setup hooks ran %d times", calls)
	}
	reproAssertUntouched(t, base, before, "a build that cannot verify the macOS extended ACLs creates nothing")
}
