package mandala

import (
	"bytes"
	"strings"
	"testing"
)

// Shared helpers of the tests for the command entry point. Mandala resolves
// the project from the directory a command starts in. Through the real entry
// point that directory is the working directory of the process; the tests of
// the entry point therefore change the working directory, which is why none of
// them runs in parallel.

const noProjectDiagnostic = "mandala: E_NO_PROJECT: no .mandala project found\n"

// runFromWorkingDirectory runs a command through the real entry point, so the
// start is the working directory of the process.
func runFromWorkingDirectory(args ...string) (int, string, string) {
	var out, diagnostics bytes.Buffer
	code := RunCurrentDirectory(args, &out, &diagnostics)
	return code, out.String(), diagnostics.String()
}

// runClaimingWorkingDirectory runs a command whose start is presented as the
// working directory of the process, without depending on where that is.
func runClaimingWorkingDirectory(start string, args ...string) (int, string, string) {
	var out, diagnostics bytes.Buffer
	code := runWithProjectStart(args, projectStart{path: start, processCWD: true}, strings.NewReader(""), &out, &diagnostics, "test")
	return code, out.String(), diagnostics.String()
}

func requireSameCommandAnswer(t *testing.T, contract string, code int, out, diagnostics string, wantCode int, wantOut, wantDiagnostics string) {
	t.Helper()
	if code != wantCode || out != wantOut || diagnostics != wantDiagnostics {
		t.Fatalf("%s: the working directory start answered differently from the named path:\n got code %d, stdout %q, diagnostics %q\nwant code %d, stdout %q, diagnostics %q", contract, code, out, diagnostics, wantCode, wantOut, wantDiagnostics)
	}
}

// workingDirectoryBatchInputPrecedence extends TestBatchInputErrorsPrecedeProjectResolution:
// the batch input is still checked first when the start claims to be the
// working directory of the process and is not.
func workingDirectoryBatchInputPrecedence(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	malformed := writeBatchFile(t, `{"batch_version":1,"operations":[}`)
	t.Chdir(t.TempDir())
	const contract = "a malformed batch input is reported before the project is resolved"
	code, out, diagnostics := runClaimingWorkingDirectory(dir, "batch", "--file", malformed)
	if code != 2 || out != "" {
		t.Fatalf("%s: code %d, stdout %q, diagnostics %q", contract, code, out, diagnostics)
	}
	if !strings.Contains(diagnostics, "E_BATCH_INVALID") {
		t.Fatalf("%s: diagnostics do not name the batch input: %q", contract, diagnostics)
	}
	if strings.Contains(diagnostics, "E_NO_PROJECT") || strings.Contains(diagnostics, "E_STATE_INVALID") {
		t.Fatalf("%s: project resolution answered before the batch input was checked: %q", contract, diagnostics)
	}
}
