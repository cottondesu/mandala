package mandala

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSanitizeGitEnvironmentRemovesGitOverrides(t *testing.T) {
	// Given
	environment := []string{
		"PATH=/usr/bin",
		"HOME=/home/test",
		"XDG_CONFIG_HOME=/home/test/.config",
		"git_dir=/outside/repository",
		"GIT_WORK_TREE=/outside/worktree",
		"GIT_COMMON_DIR=/outside/common",
		"GIT_INDEX_FILE=/outside/index",
		"GIT_OBJECT_DIRECTORY=/outside/objects",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=/outside/alternate-objects",
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_GLOB_PATHSPECS=1",
		"GIT_NOGLOB_PATHSPECS=1",
		"GIT_ICASE_PATHSPECS=1",
		"GIT_CONFIG=/outside/config",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_GLOBAL=/outside/global-config",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_PARAMETERS=core.excludesfile=/outside/ignore",
		"GIT_CONFIG_SYSTEM=/outside/system-config",
		"git_config_key_0=core.excludesfile",
		"GIT_CONFIG_VALUE_0=/outside/ignore",
		"GIT_CEILING_DIRECTORIES=/outside/ceiling",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM=0",
	}

	// When
	got := sanitizeGitEnvironment(environment)

	// Then
	want := []string{
		"PATH=/usr/bin",
		"HOME=/home/test",
		"XDG_CONFIG_HOME=/home/test/.config",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sanitized environment = %q, want %q", got, want)
	}
}

func TestGitDiagnosticDoesNotExposeGitStderr(t *testing.T) {
	result := gitCommandResult{
		stderr:   "secret path\x1b[31m\n",
		exitCode: 128,
	}

	diagnostic := gitDiagnostic(result)

	if diagnostic != "git exited with status 128" || strings.Contains(diagnostic, "secret") || strings.Contains(diagnostic, "\x1b") {
		t.Fatalf("diagnostic = %q", diagnostic)
	}
}

func TestLimitedOutputFlagsTruncation(t *testing.T) {
	output := limitedOutput{limit: 4}

	if _, err := output.Write([]byte("ab")); err != nil || output.truncated || output.String() != "ab" {
		t.Fatalf("within the limit: truncated=%t output=%q err=%v", output.truncated, output.String(), err)
	}

	if _, err := output.Write([]byte("cdef")); err != nil || !output.truncated || output.String() != "abcd" {
		t.Fatalf("beyond the limit: truncated=%t output=%q err=%v", output.truncated, output.String(), err)
	}

	// The flag survives further writes and the data stays at the limit.
	if _, err := output.Write([]byte("gh")); err != nil || !output.truncated || output.String() != "abcd" {
		t.Fatalf("after the limit: truncated=%t output=%q err=%v", output.truncated, output.String(), err)
	}

	exact := limitedOutput{limit: 3}
	if _, err := exact.Write([]byte("abc")); err != nil || exact.truncated || exact.String() != "abc" {
		t.Fatalf("exactly at the limit: truncated=%t output=%q err=%v", exact.truncated, exact.String(), err)
	}
}

func TestRunGitCommandReportsTruncatedOutput(t *testing.T) {
	root := initFixtureRepository(t, nil)
	blob := runFixtureGit(t, root, bytes.Repeat([]byte("x"), gitOutputLimit+1024), "hash-object", "-w", "--stdin")

	overflowing, err := runGitCommand(requireGit(t), root, "cat-file", "-p", blob)

	if err != nil || overflowing.exitCode != 0 || !overflowing.stdoutTruncated || len(overflowing.stdout) != gitOutputLimit {
		t.Fatalf("output beyond the limit: exit=%d truncated=%t len=%d err=%v",
			overflowing.exitCode, overflowing.stdoutTruncated, len(overflowing.stdout), err)
	}

	complete, err := runGitCommand(requireGit(t), root, "rev-parse", "--is-inside-work-tree")

	if err != nil || complete.exitCode != 0 || complete.stdoutTruncated || complete.stdout != "true\n" {
		t.Fatalf("output within the limit: exit=%d truncated=%t stdout=%q err=%v",
			complete.exitCode, complete.stdoutTruncated, complete.stdout, err)
	}
}

func TestFramedGitPathAcceptsOneCompleteRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".git")
	tests := []struct {
		name      string
		stdout    string
		truncated bool
		want      string
	}{
		{name: "LF-terminated record", stdout: path + "\n", want: path},
		{name: "one trailing CR", stdout: path + "\r\n", want: path},
		{name: "two trailing CRs", stdout: path + "\r\r\n"},
		{name: "interior CR", stdout: filepath.Join(filepath.Dir(path), "\r.git") + "\n"},
		{name: "no final LF", stdout: path},
		{name: "two records", stdout: path + "\n" + path + "\n"},
		{name: "empty record", stdout: "\n"},
		{name: "relative record", stdout: filepath.Join("project", ".git") + "\n"},
		{name: "complete record flagged as truncated", stdout: path + "\n", truncated: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := framedGitPath(gitCommandResult{stdout: test.stdout, stdoutTruncated: test.truncated})

			if ok != (test.want != "") || got != test.want {
				t.Fatalf("framedGitPath(%q) = %q, %t; want %q, %t", test.stdout, got, ok, test.want, test.want != "")
			}
		})
	}
}
