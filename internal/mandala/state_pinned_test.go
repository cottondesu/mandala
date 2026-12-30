package mandala

import (
	"path/filepath"
	"testing"
)

// TestStateSaveRefusesRebindForEveryCommand checks that add, mark, done and
// batch apply share one save path, and that each refuses a rebind of the
// project between its load and its save under the same contract.
func TestStateSaveRefusesRebindForEveryCommand(t *testing.T) {
	const contract = rebindContract + " (every save command)"
	input := writeBatchFile(t, batchDocument(batchAdd("gamma")))
	commands := []struct {
		name  string
		args  []string
		batch bool
	}{
		{name: "add", args: []string{"add", "gamma"}},
		{name: "mark", args: []string{"mark", "beta", "done"}},
		{name: "done", args: []string{"done", "beta"}},
		{name: "batch apply", args: []string{"--file", input}, batch: true},
	}
	variants := []rebindVariant{projectPathRebind(false), stateDirectoryRebind(false)}
	for _, command := range commands {
		for _, variant := range variants {
			t.Run(command.name+"/"+variant.name, func(t *testing.T) {
				f := newRebindPair(t, "goal A", "alpha", "beta")
				requireSaveRefusesRebind(t, contract, f, variant, func(root string) (int, string, string) {
					if command.batch {
						return runBatchCommand(root, "", command.args...)
					}
					return runTestCommand(root, command.args...)
				})
			})
		}
	}
}

// TestPinnedStateHandleWritesOnlyToOpenedDirectory checks the invariant that
// the save-time confirmation rests on (design section 6.2): once the handles
// are accepted, a state write goes only through the state directory object the
// command opened, whatever the published path leads to afterwards.
//
//   - Without a rebind, the bytes land in the opened directory.
//   - A later rebind, injected into the real save after its confirmation
//     passed and before its publication, is not observed by that run: the
//     confirmation detects only a change that happened before it. The
//     publication still writes only into the opened directory object, at its
//     new location, and the state that now sits at the published path keeps
//     its bytes, mode, mtime and identity.
//
// The later rebind here is distinct from the load-to-save path of the B1 and
// B2 tests, where the rebind happens between the load and the save and the
// command refuses. It is also distinct from the init race guard, which keeps
// init from replacing a state that appears before its publication.
func TestPinnedStateHandleWritesOnlyToOpenedDirectory(t *testing.T) {
	const contract = "pinned save wrote outside the opened directory"
	const goal = "pinned"
	want := appliedBatchState(t, goal, batchDocument(batchAdd("beta")), "alpha")

	t.Run("no rebind", func(t *testing.T) {
		root := newReproProject(t, filepath.Join(t.TempDir(), "proj"), goal, "alpha")
		dirBefore := directoryIdentity(t, filepath.Join(root, ".mandala"))
		p, err := selectExactProject(root)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		s, err := p.load()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Add("beta", false); err != nil {
			t.Fatal(err)
		}
		if err := p.save(s); err != nil {
			t.Fatal(err)
		}
		// The bytes the CLI writes for the same change, and nothing else.
		requireStateFileBytes(t, contract, batchStatePath(root), want)
		requireOnlyStateFile(t, root)
		requireSameDirectory(t, contract, filepath.Join(root, ".mandala"), dirBefore)
		if err := p.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		// Close is idempotent, and a closed project does not read or write.
		if err := p.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		if _, err := p.load(); err == nil {
			t.Fatal("load through a closed project succeeded")
		}
	})

	variants := []rebindVariant{projectPathRebind(false), stateDirectoryRebind(false)}
	for _, variant := range variants {
		t.Run("later rebind: "+variant.name, func(t *testing.T) {
			f := newRebindPair(t, goal, "alpha")
			ownDirBefore := directoryIdentity(t, filepath.Join(f.p1, ".mandala"))
			staged := snapshotStateFile(t, variant.staged(f))
			decoy := snapshotStateFile(t, f.decoyState)

			attempt := interposeLaterRebind(t, func(s *stateFixtureSwap) error { return variant.swap(s, f) })
			code, out, diagnostics := runStateReproBounded(t, contract, func() (int, string, string) {
				return runTestCommand(f.p1, "add", "beta")
			})
			checkSuccess := func() {
				if code != 0 || out != "" || diagnostics != "" {
					t.Fatalf("%s: add after a later rebind: exit=%d stdout=%q stderr=%q", contract, code, out, diagnostics)
				}
			}
			if !attempt.requirePerformed(t, contract, func() {
				checkSuccess()
				requireStateFileBytes(t, contract, batchStatePath(f.p1), want)
				ownDir := filepath.Join(f.p1, ".mandala")
				requireSameDirectory(t, contract, ownDir, ownDirBefore)
				requireNoStateTempFiles(t, contract, ownDir)
				requireUnmovedForeignState(t, contract, staged, decoy)
			}) {
				return
			}

			// The run already passed its confirmation, so it does not observe
			// the later rebind and reports success.
			checkSuccess()
			// The publication writes through the held state directory only:
			// into the first project's directory object, at its new location.
			foreign := staged
			foreign.path = variant.foreign(f)
			foreign.requireUnchanged(t, contract+": the later rebind sent the write to another project's state")
			requireNoStateTempFiles(t, contract, filepath.Dir(foreign.path))
			requireStateFileBytes(t, contract+": the first project's own state did not receive the write", variant.own(f), want)
			requireSameDirectory(t, contract, variant.ownDir(f), ownDirBefore)
			requireNoStateTempFiles(t, contract, variant.ownDir(f))
		})
	}
}
