package mandala

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// Normal-operation guard. A fix for findings csf_63f8d40e3daf9616b9c26584 and
// csf_e9674c91be0e1bf01d5c6ff9 must not change what the tool writes when
// nothing is rebound. These tests pass on the baseline.

const roundTripContract = "state encoding changed"

// TestB5StateRoundTripStable checks that Load followed by Save reproduces
// state.json byte for byte, and that an API mutation serializes exactly like
// the same CLI mutation.
func TestB5StateRoundTripStable(t *testing.T) {
	root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "round trip", "zeta", "alpha")
	if code, _, diagnostics := runTestCommand(root, "mark", "zeta", "done"); code != 0 {
		t.Fatal(diagnostics)
	}
	before := readBatchState(t, root)

	for round := 1; round <= 3; round++ {
		state, err := loadStateReproBounded(t, roundTripContract, root)
		if err != nil {
			t.Fatalf("load (round %d): %v", round, err)
		}
		if err := saveThroughProject(t, root, state); err != nil {
			t.Fatalf("save (round %d): %v", round, err)
		}
		requireStateFileBytes(t, roundTripContract+": Load followed by Save without a mutation rewrote state.json", batchStatePath(root), before)
	}
	requireOnlyStateFile(t, root)

	api := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "round trip", "zeta", "alpha")
	state, err := loadStateReproBounded(t, roundTripContract, api)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := state.Add("mid", false); err != nil {
		t.Fatalf("add mid through the API: %v", err)
	}
	if err := saveThroughProject(t, api, state); err != nil {
		t.Fatalf("save: %v", err)
	}
	cli := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "round trip", "zeta", "alpha", "mid")
	if want, got := readBatchState(t, cli), readBatchState(t, api); !bytes.Equal(want, got) {
		t.Fatalf("%s: `add mid` through the API and through the CLI wrote different state files\napi=%s\ncli=%s", roundTripContract, got, want)
	}
}

// TestB5BatchRoundTripByteIdentical checks that batch apply writes the same
// bytes whatever the operation order, and that a semantic no-op does not save.
func TestB5BatchRoundTripByteIdentical(t *testing.T) {
	contract := roundTripContract + " (batch apply)"
	apply := func(root, doc string) {
		t.Helper()
		input := writeBatchFile(t, doc)
		code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
			return runBatchCommand(root, "", "--file", input)
		})
		if code != 0 || out != "" || diagnostics != "" {
			t.Fatalf("apply: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
		}
	}

	forward := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "batch round trip", "alpha")
	backward := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "batch round trip", "alpha")
	apply(forward, batchDocument(batchAdd("zeta"), batchAdd("beta")))
	apply(backward, batchDocument(batchAdd("beta"), batchAdd("zeta")))
	apply(forward, batchDocument(batchMark("zeta", "done"), batchMark("beta", "na")))
	apply(backward, batchDocument(batchMark("beta", "na"), batchMark("zeta", "done")))
	if want, got := readBatchState(t, forward), readBatchState(t, backward); !bytes.Equal(want, got) {
		t.Fatalf("%s: applying the same operations in a different order wrote different state files\nforward=%s\nbackward=%s", contract, want, got)
	}

	applied := readBatchState(t, forward)
	mtime := batchStateModTime(t, forward)
	identity := batchStateIdentity(t, forward)
	saves := 0
	withSaveStateInterposer(t, func(p *project, s State, save func(*project, State) error) error {
		saves++
		return save(p, s)
	})
	apply(forward, batchDocument(batchMark("zeta", "done"), batchMark("beta", "na")))
	if saves != 0 {
		t.Errorf("%s: a no-op apply reached Save %d time(s), want 0", contract, saves)
	}
	requireStateUnchanged(t, forward, applied, mtime, identity)
	requireOnlyStateFile(t, forward)
}

// TestB5BatchDryRunWritesNothing checks that a dry-run previews a change
// without touching state.json or reaching Save.
func TestB5BatchDryRunWritesNothing(t *testing.T) {
	const contract = "dry-run wrote state"
	root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), "dry run", "alpha")
	input := writeBatchFile(t, batchDocument(batchAdd("beta")))
	before := readBatchState(t, root)
	mtime := batchStateModTime(t, root)
	identity := batchStateIdentity(t, root)

	saves := 0
	withSaveStateInterposer(t, func(p *project, s State, save func(*project, State) error) error {
		saves++
		return save(p, s)
	})
	for _, args := range [][]string{
		{"--file", input, "--dry-run"},
		{"--file", input, "--dry-run", "--json"},
	} {
		code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
			return runBatchCommand(root, "", args...)
		})
		if code != 0 || diagnostics != "" || !strings.Contains(out, "beta") {
			t.Fatalf("%s: dry-run %v: exit=%d stdout=%q stderr=%q", contract, args, code, out, diagnostics)
		}
		requireStateUnchanged(t, root, before, mtime, identity)
		requireOnlyStateFile(t, root)
	}
	if saves != 0 {
		t.Errorf("%s: dry-run reached Save %d time(s), want 0", contract, saves)
	}

	// Control: the real apply of the same document does change state.
	code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
		return runBatchCommand(root, "", "--file", input)
	})
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("apply: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
	if saves != 1 || bytes.Equal(readBatchState(t, root), before) {
		t.Fatalf("control apply: saves=%d, state changed=%v", saves, !bytes.Equal(readBatchState(t, root), before))
	}
}
