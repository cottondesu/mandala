//go:build !linux && !darwin

package mandala

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests hold on the platforms whose process working directory is known
// to Mandala only as a pathname: Windows and every other build that is neither
// Linux nor macOS. No expectation is established for the start directory
// there, so selection answers exactly as it does for a named path. None of the
// helpers below reports a skip: the shared tests call them, and on these
// platforms they either run the same assertion or add no case.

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
// command entry point on a platform without a working directory identity: the
// start of a command given through the working directory behaves exactly as the
// same directory given as a named path, including absence and a refusal.
func TestPathOnlyProjectStartKeepsPlatformSelection(t *testing.T) {
	f := newSelectionFixture(t)
	status := selectionOps[0]

	if expectation, err := validatedProjectIdentity(nil, true); err != nil || expectation != nil {
		t.Fatalf("validatedProjectIdentity established an expectation on a platform without a working directory identity: %v, %v", expectation, err)
	}

	t.Run("current directory", func(t *testing.T) {
		t.Chdir(f.project)
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		wantCode, wantOut, wantDiagnostics := status.run(t, f.project, nil)
		requireSameCommandAnswer(t, "status from the working directory", code, out, diagnostics, wantCode, wantOut, wantDiagnostics)
	})

	t.Run("relative override", func(t *testing.T) {
		t.Chdir(f.base)
		code, out, diagnostics := runFromWorkingDirectory("--project", "project", "status", "--json")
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
		t.Chdir(handleEmptyDirectory(t, f, "empty"))
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		requireStateRefusal(t, "no project above an empty working directory", code, out, diagnostics, noProjectDiagnostic)
	})

	t.Run("invalid boundary", func(t *testing.T) {
		invalid := handleEmptyDirectory(t, f, "invalid")
		if err := os.WriteFile(filepath.Join(invalid, ".mandala"), []byte("not a directory"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(invalid)
		code, out, diagnostics := runFromWorkingDirectory("status", "--json")
		const prefix = "mandala: E_STATE_INVALID: "
		if code != 2 || out != "" || !strings.HasPrefix(diagnostics, prefix) {
			t.Fatalf("an invalid boundary is refused with the selection diagnostic: code %d, stdout %q, diagnostics %q", code, out, diagnostics)
		}
	})
}
