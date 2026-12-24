//go:build unix

package mandala

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Finding csf_e9674c91be0e1bf01d5c6ff9 (CWE-367): loadFromDirectory checks the
// type of state.json with lstat and then opens it with a blocking open. A FIFO
// that replaces the file in between makes the open wait for a writer forever,
// before the opened-file type check can run.
//
// TestB3StateOpenDoesNotBlockOnFIFO swaps state.json for a FIFO with no writer
// at that point, through the openStateFile seam. The read must return promptly
// with E_STATE_INVALID. When it does not, the test opens the FIFO for writing
// to release the blocked reader, waits for the goroutine to finish, removes
// the FIFO, and fails. O_WRONLY|O_NONBLOCK never blocks itself: it fails with
// ENXIO when no reader is waiting.

const stateFIFOContract = "state read blocked"

func TestB3StateOpenDoesNotBlockOnFIFO(t *testing.T) {
	batchInput := writeBatchFile(t, batchDocument(batchAdd("beta")))
	cases := []struct {
		name    string
		observe func(root string) string
	}{
		{"load", func(root string) string {
			_, err := Load(root)
			return observedProblem(err)
		}},
		{"status-command", func(root string) string {
			return observedCommand(runTestCommand(root, "status"))
		}},
		{"batch-apply-command", func(root string) string {
			return observedCommand(runBatchCommand(root, "", "--file", batchInput))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireStateOpenNeverBlocks(t, tc.name, tc.observe)
		})
	}
}

// requireStateOpenNeverBlocks runs observe against a project whose state.json
// is swapped for a FIFO between the lstat type check and the open. It leaves
// no goroutine or FIFO behind on any path.
func requireStateOpenNeverBlocks(t *testing.T, entry string, observe func(root string) string) {
	t.Helper()
	contract := stateFIFOContract + " (" + entry + ")"
	root := initBatchProject(t, "state fifo swap")
	if code, _, diagnostics := runTestCommand(root, "add", "alpha"); code != 0 {
		t.Fatal(diagnostics)
	}
	statePath := batchStatePath(root)
	backup := statePath + ".orig"
	before := readBatchState(t, root)
	mtime := batchStateModTime(t, root)
	identity := batchStateIdentity(t, root)

	var swapped bool
	var swapErr error
	withStateOpenHook(t, func(*os.Root) error {
		swapped = true
		if err := os.Rename(statePath, backup); err != nil {
			swapErr = err
			return err
		}
		if err := syscall.Mkfifo(statePath, 0o600); err != nil {
			swapErr = err
			return err
		}
		return nil
	})
	// restore puts the original file back. The backup exists only once the
	// hook renamed the state file, so it is safe to call more than once, and
	// it runs before the TempDir cleanup whatever happens.
	restore := func() {
		t.Helper()
		if _, err := os.Lstat(backup); err != nil {
			return
		}
		if err := os.Remove(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove %s: %v", statePath, err)
			return
		}
		if err := os.Rename(backup, statePath); err != nil {
			t.Errorf("restore %s: %v", statePath, err)
		}
	}
	t.Cleanup(restore)

	done := make(chan string, 1)
	start := time.Now()
	go func() { done <- observe(root) }()
	select {
	case observed := <-done:
		// observe returned, so the hook has finished and its reports can be
		// read without a race.
		if swapErr != nil {
			t.Fatalf("FIFO swap fixture failed: %v", swapErr)
		}
		if !swapped {
			t.Fatal("openStateFile seam did not run")
		}
		restore()
		if !strings.Contains(observed, "E_STATE_INVALID") {
			t.Fatalf("%s: the read did not reject a FIFO standing in for state.json; safety contract: state.json must be verified as a regular file without blocking, want E_STATE_INVALID, got %q", contract, observed)
		}
		requireStateUnchanged(t, root, before, mtime, identity)
		requireOnlyStateFile(t, root)
		t.Logf("%s: returned in %v with %q", contract, time.Since(start), observed)
	case <-time.After(stateReproLimit):
		// Release the blocked reader so nothing is left behind, then fail.
		writer, writerErr := os.OpenFile(statePath, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if writerErr != nil {
			t.Errorf("%s: could not open the FIFO for writing to release the blocked read: %v", contract, writerErr)
		}
		select {
		case observed := <-done:
			t.Logf("%s: the read returned only after the FIFO was opened for writing, with %q", contract, observed)
		case <-time.After(2 * time.Second):
			if writer != nil {
				writer.Close()
			}
			t.Fatalf("%s: the read did not return within %v even after the blocked open was released", contract, 2*time.Second)
		}
		if writer != nil {
			writer.Close()
		}
		t.Fatalf("%s: %s did not return within %v after state.json was swapped for a FIFO between the lstat type check and the open (CWE-367, finding csf_e9674c91be0e1bf01d5c6ff9); safety contract: a state read must verify the type of the file it opened without waiting for a writer", contract, entry, stateReproLimit)
	}
}

// observedProblem renders an error as "<code>: <message>" for Problem values
// and as its text otherwise; a nil error renders as empty.
func observedProblem(err error) string {
	if err == nil {
		return ""
	}
	var p *Problem
	if errors.As(err, &p) {
		return p.Code + ": " + p.Message
	}
	return err.Error()
}

// observedCommand renders a failed command as its stderr line. A command that
// did not fail with exit 2 and empty stdout renders as empty.
func observedCommand(code int, out, diagnostics string) string {
	if code != 2 || out != "" || diagnostics == "" {
		return ""
	}
	return strings.TrimSuffix(diagnostics, "\n")
}
