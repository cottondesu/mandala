//go:build !linux && !darwin

package mandala

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// These tests hold on the platforms whose process working directory is known
// to Mandala only as a pathname: Windows and every other build that is neither
// Linux nor macOS. No expectation is established for the start directory
// there. Windows refuses that start and any relative --project outright, since
// their protection cannot be proven; the remaining platforms answer as they do
// for a named path. None of the helpers below reports a skip: the shared tests
// call them, and on these platforms they either run the same assertion or add
// no case.

func startRefusalHandleCases() []handleOutcomeCase { return nil }

// workingDirectorySearchOnlyAncestor and workingDirectorySearchOnlyExactTarget
// add nothing here: the working directory carries no identity that a
// search-only start could disagree with.
func workingDirectorySearchOnlyAncestor(*testing.T)    {}
func workingDirectorySearchOnlyExactTarget(*testing.T) {}

// workingDirectoryStartRefusal runs the same start as the descriptor check of
// the Unix start files and keeps only the descriptor assertion: the refusal
// itself belongs to the platforms that bind the start to the working directory.
func workingDirectoryStartRefusal(t *testing.T, before projectHandleDescriptorReading) {
	t.Helper()
	f := newSelectionFixture(t)
	t.Chdir(f.base)
	runClaimingWorkingDirectory(f.project, "status", "--json")
	if err := projectHandleDescriptorLeak(before, readProjectHandleDescriptors(t)); err != nil {
		t.Fatal(err)
	}
}

// TestPathOnlyProjectStartKeepsPlatformSelection pins the contract of the
// command entry point on a platform without a working directory identity. On
// Windows the working directory and a relative --project do not select a
// project at all: both are refused with E_STATE_INVALID before anything is
// opened, because their protection cannot be proven, while an absolute
// --project behaves exactly as the same directory given as a named path,
// including absence and a refusal. The test keeps its ID; the two selection
// forms it used to expect to succeed are the ones the safety design refuses.
func TestPathOnlyProjectStartKeepsPlatformSelection(t *testing.T) {
	f := newSelectionFixture(t)
	status := selectionOps[0]
	windows := runtime.GOOS == "windows"

	if expectation, err := validatedProjectIdentity(nil, true); err != nil || expectation != nil {
		t.Fatalf("validatedProjectIdentity established an expectation on a platform without a working directory identity: %v, %v", expectation, err)
	}

	t.Run("current directory", func(t *testing.T) {
		t.Chdir(f.project)
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		if windows {
			requireStateRefusal(t, "status from the working directory", code, out, diagnostics,
				"mandala: E_STATE_INVALID: selecting a project from the working directory is not supported on Windows; pass --project C:\\path\\to\\project\n")
			return
		}
		wantCode, wantOut, wantDiagnostics := status.run(t, f.project, nil)
		requireSameCommandAnswer(t, "status from the working directory", code, out, diagnostics, wantCode, wantOut, wantDiagnostics)
	})

	t.Run("relative override", func(t *testing.T) {
		t.Chdir(f.base)
		code, out, diagnostics := runFromWorkingDirectory("--project", "project", "status", "--json")
		if windows {
			requireStateRefusal(t, "status with a relative --project from the working directory", code, out, diagnostics,
				"mandala: E_STATE_INVALID: --project \"project\" must be a fully qualified local drive path such as C:\\path\\to\\project on Windows\n")
			return
		}
		wantCode, wantOut, wantDiagnostics := status.run(t, f.project, nil)
		requireSameCommandAnswer(t, "status with a relative --project from the working directory", code, out, diagnostics, wantCode, wantOut, wantDiagnostics)
	})

	t.Run("absolute override", func(t *testing.T) {
		t.Chdir(f.base)
		code, out, diagnostics := runFromWorkingDirectory("--project", f.project, "status", "--json")
		wantCode, wantOut, wantDiagnostics := status.run(t, f.project, nil)
		requireSameCommandAnswer(t, "status with an absolute --project from the working directory", code, out, diagnostics, wantCode, wantOut, wantDiagnostics)
	})

	t.Run("absent boundary", func(t *testing.T) {
		empty := handleEmptyDirectory(t, f, "empty")
		if windows {
			t.Chdir(f.base)
			code, out, diagnostics := runFromWorkingDirectory("--project", empty, "status", "--json")
			requireStateRefusal(t, "no project in an explicitly named empty directory", code, out, diagnostics, noProjectDiagnostic)
			return
		}
		t.Chdir(empty)
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		requireStateRefusal(t, "no project above an empty working directory", code, out, diagnostics, noProjectDiagnostic)
	})

	t.Run("invalid boundary", func(t *testing.T) {
		invalid := handleEmptyDirectory(t, f, "invalid")
		if err := os.WriteFile(filepath.Join(invalid, ".mandala"), []byte("not a directory"), 0600); err != nil {
			t.Fatal(err)
		}
		if windows {
			t.Chdir(f.base)
			code, out, diagnostics := runFromWorkingDirectory("--project", invalid, "status", "--json")
			requireInvalidBoundaryRefusal(t, code, out, diagnostics)
			return
		}
		t.Chdir(invalid)
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		requireInvalidBoundaryRefusal(t, code, out, diagnostics)
	})
}

func requireInvalidBoundaryRefusal(t *testing.T, code int, out, diagnostics string) {
	t.Helper()
	const prefix = "mandala: E_STATE_INVALID: "
	if code != 2 || out != "" || !strings.HasPrefix(diagnostics, prefix) {
		t.Fatalf("an invalid boundary is refused with the selection diagnostic: code %d, stdout %q, diagnostics %q", code, out, diagnostics)
	}
}
