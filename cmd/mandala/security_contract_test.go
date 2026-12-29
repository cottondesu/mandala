package main

// Security contract cases P03, P06–P08, C01–C05 and I01–I05 of
// acceptance-and-compatibility.md (security P5), exercised through the real
// binary on every supported system. Each case runs in every test job of its
// systems; ci.yml verifies the per-system mandatory list against the test
// events, so a case must never skip. Platform-dependent fixtures (modes on
// Linux and macOS, access lists on Windows) come from the security_hook
// files.

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type result struct {
	code        int
	out         string
	diagnostics string
}

// run drives the binary with the arguments exactly as given.
func run(t *testing.T, binary, dir string, args ...string) result {
	t.Helper()
	code, out, diagnostics := invokeCLI(t, binary, dir, args...)
	return result{code: code, out: out, diagnostics: diagnostics}
}

// runProject names the project of dir explicitly where the system requires
// it and selects it from the working directory elsewhere.
func runProject(t *testing.T, binary, dir string, args ...string) result {
	t.Helper()
	code, out, diagnostics := invokeProjectCLI(t, binary, dir, args...)
	return result{code: code, out: out, diagnostics: diagnostics}
}

func requireSuccess(t *testing.T, label string, r result) {
	t.Helper()
	if r.code != 0 || r.out != "" || r.diagnostics != "" {
		t.Fatalf("%s: exit=%d stdout=%q stderr=%q, want exit 0 with empty streams", label, r.code, r.out, r.diagnostics)
	}
}

// requireRefusal demands the documented refusal shape: exit 2, nothing on
// stdout, and a single diagnostic line with the given prefix and suffix.
func requireRefusal(t *testing.T, label string, r result, prefix, suffix string) {
	t.Helper()
	if r.code != 2 || r.out != "" || !strings.HasPrefix(r.diagnostics, prefix) || !strings.HasSuffix(r.diagnostics, suffix) || strings.Count(r.diagnostics, "\n") != 1 || !strings.HasSuffix(r.diagnostics, "\n") {
		t.Fatalf("%s: exit=%d stdout=%q stderr=%q, want exit 2, empty stdout and one line with prefix %q and suffix %q", label, r.code, r.out, r.diagnostics, prefix, suffix)
	}
}

// requireTrustRefusal demands the refusal of a directory that cannot be
// trusted for its role, with its reason on the same line.
func requireTrustRefusal(t *testing.T, label string, r result, role string) {
	t.Helper()
	prefix := "mandala: E_STATE_INVALID: " + role + " \""
	if r.code != 2 || r.out != "" || !strings.HasPrefix(r.diagnostics, prefix) || !strings.Contains(r.diagnostics, "\" cannot be trusted: ") || strings.Count(r.diagnostics, "\n") != 1 || !strings.HasSuffix(r.diagnostics, "\n") {
		t.Fatalf("%s: exit=%d stdout=%q stderr=%q, want exit 2, empty stdout and one %s refusal", label, r.code, r.out, r.diagnostics, role)
	}
}

func requireNoProject(t *testing.T, label string, r result) {
	t.Helper()
	requireRefusal(t, label, r, "mandala: E_NO_PROJECT: ", "\n")
}

func statePath(root string) string {
	return filepath.Join(root, ".mandala", "state.json")
}

func boundaryPath(root string) string {
	return filepath.Join(root, ".mandala")
}

func requireState(t *testing.T, root string) []byte {
	t.Helper()
	data, err := os.ReadFile(statePath(root))
	if err != nil {
		t.Fatalf("state.json of %s: %v", root, err)
	}
	return data
}

func requireNoState(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Lstat(statePath(root)); !os.IsNotExist(err) {
		t.Fatalf("state.json of %s still exists (err = %v)", root, err)
	}
}

// requireEmptyBoundary requires the state directory to remain as a held,
// empty boundary.
func requireEmptyBoundary(t *testing.T, root string) {
	t.Helper()
	requireBoundaryEntries(t, root)
}

func requireBoundaryEntries(t *testing.T, root string, want ...string) {
	t.Helper()
	info, err := os.Stat(boundaryPath(root))
	if err != nil || !info.IsDir() {
		t.Fatalf(".mandala of %s must remain a directory (info = %v, err = %v)", root, info, err)
	}
	entries, err := os.ReadDir(boundaryPath(root))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	wantCopy := append([]string(nil), want...)
	sort.Strings(wantCopy)
	if !reflect.DeepEqual(names, wantCopy) {
		t.Fatalf(".mandala of %s holds %v, want %v", root, names, wantCopy)
	}
}

func initProject(t *testing.T, binary, root, goal string) {
	t.Helper()
	requireSuccess(t, "init "+root, runProject(t, binary, root, "init", goal))
}

func requireProjectDir(t *testing.T, base string) string {
	t.Helper()
	project := filepath.Join(base, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	return project
}

type treeEntry struct {
	mode    fs.FileMode
	dir     bool
	modTime string
	content string
}

// snapshotTree records every entry below root: mode, kind, modification time
// and content, so that a refusal can be shown to have changed nothing.
func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()
	tree := map[string]treeEntry{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := treeEntry{mode: info.Mode(), dir: d.IsDir()}
		if !d.IsDir() {
			entry.modTime = info.ModTime().Format("2006-01-02T15:04:05.000000000")
			if info.Mode()&fs.ModeSymlink != 0 {
				entry.content, err = os.Readlink(path)
			} else {
				data, err := os.ReadFile(path)
				if err == nil {
					entry.content = string(data)
				}
			}
			if err != nil {
				return err
			}
		}
		tree[rel] = entry
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return tree
}

// requireUnchangedTree proves that nothing below root was created, removed,
// rewritten or re-permissioned since the snapshot.
func requireUnchangedTree(t *testing.T, label, root string, before map[string]treeEntry) {
	t.Helper()
	after := snapshotTree(t, root)
	changed := false
	for _, key := range mergedKeys(before, after) {
		if !reflect.DeepEqual(before[key], after[key]) {
			changed = true
			t.Errorf("%s: %s changed: before %+v, after %+v", label, key, before[key], after[key])
		}
	}
	if changed {
		t.FailNow()
	}
}

func mergedKeys(maps ...map[string]treeEntry) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range maps {
		for key := range m {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

func commandLabel(args []string) string {
	return "mandala " + strings.Join(args, " ")
}

// P03: an explicit absolute path selects the project on every system; every
// command names it and nothing is selected from the working directory. The
// Windows non-administrative control of the same selection runs in the
// standard-user preflight step of the Windows test job.
func TestSecurityP03ExplicitAbsolutePathControl(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	elsewhere := t.TempDir()
	for _, command := range [][]string{{"init", "Explicit control"}, {"add", "smoke"}} {
		requireSuccess(t, commandLabel(command), run(t, binary, elsewhere, append([]string{"--project", project}, command...)...))
	}
	r := run(t, binary, elsewhere, "--project", project, "status", "--json")
	if r.code != 1 || r.diagnostics != "" {
		t.Fatalf("status: exit=%d stdout=%q stderr=%q", r.code, r.out, r.diagnostics)
	}
	var status struct {
		SchemaVersion int    `json:"schema_version"`
		Goal          string `json:"goal"`
		Cells         int    `json:"cells"`
	}
	if err := json.Unmarshal([]byte(r.out), &status); err != nil {
		t.Fatalf("status output %q: %v", r.out, err)
	}
	if status.SchemaVersion != 1 || status.Goal != "Explicit control" || status.Cells != 1 {
		t.Fatalf("status rendered another project than the selected one: %+v", status)
	}
	requireSuccess(t, "clean", run(t, binary, elsewhere, "--project", project, "clean"))
	requireNoState(t, project)
	requireEmptyBoundary(t, project)
	if _, err := os.Stat(filepath.Join(elsewhere, ".mandala")); !os.IsNotExist(err) {
		t.Fatalf("clean touched the working directory %s (err = %v)", elsewhere, err)
	}
}

// P06: a boundary that is not a directory is never stepped over. The
// directory holding it and every project below it are refused.
func TestSecurityP06InvalidAncestorBoundaryRejected(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	ancestor := filepath.Join(base, "ancestor")
	if err := os.Mkdir(ancestor, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ancestor, ".mandala"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := requireProjectDir(t, ancestor)
	before := snapshotTree(t, base)

	requireRefusal(t, "select the holder of the invalid boundary", run(t, binary, base, "--project", ancestor, "status"),
		"mandala: E_STATE_INVALID: ", " is not a regular directory\n")
	requireRefusal(t, "init below the invalid boundary", run(t, binary, base, "--project", project, "init", "Goal"),
		"mandala: E_STATE_INVALID: ", "cannot initialize below an existing .mandala boundary\n")
	if runtime.GOOS != "windows" {
		// Discovery from the working directory meets the invalid boundary on
		// the way up and stops there as well.
		requireRefusal(t, "discovery below the invalid boundary", run(t, binary, project, "status"),
			"mandala: E_STATE_INVALID: ", " is not a regular directory\n")
	}
	requireNoProject(t, "read below the invalid boundary", run(t, binary, base, "--project", project, "status"))
	requireSuccess(t, "clean below the invalid boundary without a project", run(t, binary, base, "--project", project, "clean"))
	requireUnchangedTree(t, "invalid ancestor", base, before)
}

// P07: a directory another principal can update is not trusted to hold the
// project; every operation is refused and nothing changes, including the
// permissions that were not rewritten.
func TestSecurityP07OtherUpdatablePathRejected(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Guarded")
	requireSuccess(t, "add kept", runProject(t, binary, project, "add", "kept"))
	state := requireState(t, project)

	t.Run("project_root", func(t *testing.T) {
		makeProjectRootUntrusted(t, project)
		defer makeProjectRootTrusted(t, project)
		before := snapshotTree(t, base)
		protection := protectionSnapshot(t, project)
		for _, command := range [][]string{{"add", "refused"}, {"status"}, {"clean"}} {
			requireTrustRefusal(t, commandLabel(command), runProject(t, binary, project, command...), "project directory")
		}
		requireUnchangedTree(t, "untrusted project root", base, before)
		requireSameProtection(t, project, protection)
	})

	t.Run("ancestor", func(t *testing.T) {
		makeAncestorUntrusted(t, base)
		defer makeAncestorTrusted(t, base)
		before := snapshotTree(t, base)
		protection := protectionSnapshot(t, base)
		for _, command := range [][]string{{"add", "refused"}, {"status"}, {"clean"}} {
			requireTrustRefusal(t, commandLabel(command), runProject(t, binary, project, command...), "ancestor directory")
		}
		requireUnchangedTree(t, "untrusted ancestor", base, before)
		requireSameProtection(t, base, protection)
	})

	if string(requireState(t, project)) != string(state) {
		t.Fatal("a refusal rewrote the state")
	}
	requireSuccess(t, "add after the protection is restored", runProject(t, binary, project, "add", "resumed"))
}

// P08: refusals leave every legitimate target and every unrelated file as
// they were, and the legitimate project keeps working.
func TestSecurityP08LegitTargetsUnchangedByRefusals(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	legit := filepath.Join(base, "legit")
	if err := os.Mkdir(legit, 0o700); err != nil {
		t.Fatal(err)
	}
	initProject(t, binary, legit, "Legitimate")
	requireSuccess(t, "add kept", runProject(t, binary, legit, "add", "kept"))
	if err := os.WriteFile(filepath.Join(legit, ".mandala", "notes.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	untrusted := requireProjectDir(t, base)
	initProject(t, binary, untrusted, "Other users may read this")
	requireSuccess(t, "add kept", runProject(t, binary, untrusted, "add", "kept"))
	makeBoundaryReadableByOthers(t, boundaryPath(untrusted))
	defer makeBoundaryPrivate(t, boundaryPath(untrusted))
	if err := os.WriteFile(filepath.Join(base, "unrelated.txt"), []byte("unrelated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, base)
	protection := protectionSnapshot(t, boundaryPath(untrusted))

	for _, command := range [][]string{{"init", "Again"}, {"add", "refused"}, {"status"}, {"show", "--json"}, {"clean"}} {
		requireTrustRefusal(t, commandLabel(command), runProject(t, binary, untrusted, command...), "state directory")
	}
	requireUnchangedTree(t, "refused untrusted project", base, before)
	requireSameProtection(t, boundaryPath(untrusted), protection)

	requireSuccess(t, "legitimate project keeps working", runProject(t, binary, legit, "add", "another"))
	requireBoundaryEntries(t, legit, "notes.txt", "state.json")
}

// C01: clean removes the valid state file alone and keeps the boundary.
func TestSecurityC01CleanDeletesOnlyValidStateAndKeepsBoundary(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Lifecycle")
	requireSuccess(t, "add smoke", runProject(t, binary, project, "add", "smoke"))
	boundary, err := os.Stat(boundaryPath(project))
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(project, ".mandala", "notes.txt"): "user notes\n",
		filepath.Join(project, "readme.md"):             "# user documentation\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	requireSuccess(t, "clean", runProject(t, binary, project, "clean"))
	requireNoState(t, project)
	after, err := os.Stat(boundaryPath(project))
	if err != nil || !os.SameFile(boundary, after) {
		t.Fatalf("clean replaced the boundary (before %v, after %v, err = %v)", boundary, after, err)
	}
	requireBoundaryEntries(t, project, "notes.txt")
	if notes, err := os.ReadFile(filepath.Join(project, ".mandala", "notes.txt")); err != nil || string(notes) != "user notes\n" {
		t.Fatalf("unrelated data in the boundary changed (%q, %v)", notes, err)
	}
	if readme, err := os.ReadFile(filepath.Join(project, "readme.md")); err != nil || string(readme) != "# user documentation\n" {
		t.Fatalf("unrelated data in the project changed (%q, %v)", readme, err)
	}
}

// C02: repeating clean succeeds against the empty boundary.
func TestSecurityC02RepeatedCleanSucceeds(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Lifecycle")
	for range 3 {
		requireSuccess(t, "repeated clean", runProject(t, binary, project, "clean"))
		requireNoState(t, project)
		requireEmptyBoundary(t, project)
	}
	plain := filepath.Join(base, "plain")
	if err := os.Mkdir(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "clean without a project", runProject(t, binary, plain, "clean"))
	if _, err := os.Stat(filepath.Join(plain, ".mandala")); !os.IsNotExist(err) {
		t.Fatalf("clean created a boundary in %s (err = %v)", plain, err)
	}
}

// C03: clean keeps a state it cannot validate and a state with another link.
func TestSecurityC03CleanKeepsStateItMustPreserve(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Lifecycle")
	requireSuccess(t, "add smoke", runProject(t, binary, project, "add", "smoke"))
	if err := os.WriteFile(filepath.Join(project, ".mandala", "notes.txt"), []byte("user notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("invalid_state", func(t *testing.T) {
		if err := os.WriteFile(statePath(project), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotTree(t, project)
		requireRefusal(t, "clean an invalid state", runProject(t, binary, project, "clean"), "mandala: E_STATE_INVALID: ", "\n")
		requireUnchangedTree(t, "invalid state", project, before)
		requireBoundaryEntries(t, project, "notes.txt", "state.json")
	})

	t.Run("hard_linked_state", func(t *testing.T) {
		if err := os.Remove(statePath(project)); err != nil {
			t.Fatal(err)
		}
		requireSuccess(t, "restore a valid state", runProject(t, binary, project, "init", "Lifecycle"))
		link := filepath.Join(base, "state-link")
		if err := os.Link(statePath(project), link); err != nil {
			t.Fatalf("link the state: %v", err)
		}
		before := snapshotTree(t, base)
		requireRefusal(t, "clean a state with a second link", runProject(t, binary, project, "clean"), "mandala: E_STATE_INVALID: state.json cannot be trusted: it has 2 hard links\n", "mandala: E_STATE_INVALID: state.json cannot be trusted: it has 2 hard links\n")
		requireUnchangedTree(t, "hard-linked state", base, before)
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		requireSuccess(t, "clean once the link is gone", runProject(t, binary, project, "clean"))
		requireNoState(t, project)
		requireBoundaryEntries(t, project, "notes.txt")
	})
}

// C04: an empty boundary stays the nearest boundary; no outer project is
// read or written through it.
func TestSecurityC04EmptyBoundaryDoesNotFallThrough(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	outer := requireProjectDir(t, base)
	// The inner boundary is created before the outer project exists, since
	// initializing inside an existing project is refused by the nesting rule.
	inner := filepath.Join(outer, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	initProject(t, binary, inner, "Inner")
	requireSuccess(t, "add inner", runProject(t, binary, inner, "add", "inner"))
	initProject(t, binary, outer, "Outer")
	requireSuccess(t, "add kept", runProject(t, binary, outer, "add", "kept"))
	outerState := requireState(t, outer)
	requireSuccess(t, "clean the inner project", runProject(t, binary, inner, "clean"))
	requireEmptyBoundary(t, inner)

	t.Run("explicit", func(t *testing.T) {
		before := snapshotTree(t, base)
		for _, command := range [][]string{{"add", "refused"}, {"status"}, {"show", "--json"}} {
			requireNoProject(t, commandLabel(command), run(t, binary, base, append([]string{"--project", inner}, command...)...))
		}
		requireUnchangedTree(t, "empty boundary", base, before)
	})
	if runtime.GOOS != "windows" {
		t.Run("discovery", func(t *testing.T) {
			before := snapshotTree(t, base)
			for _, command := range [][]string{{"add", "refused"}, {"status"}} {
				requireNoProject(t, commandLabel(command), run(t, binary, inner, command...))
			}
			requireUnchangedTree(t, "empty boundary", base, before)
		})
	}
	if string(requireState(t, outer)) != string(outerState) {
		t.Fatal("the outer project's state changed through an empty inner boundary")
	}
}

// C05: a cleaned boundary initializes again at the same location.
func TestSecurityC05ReinitializeSameLocationAfterClean(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "First")
	boundary, err := os.Stat(boundaryPath(project))
	if err != nil {
		t.Fatal(err)
	}
	requireSuccess(t, "clean", runProject(t, binary, project, "clean"))
	requireNoState(t, project)
	requireEmptyBoundary(t, project)
	initProject(t, binary, project, "Second")
	requireSuccess(t, "add resumed", runProject(t, binary, project, "add", "resumed"))
	after, err := os.Stat(boundaryPath(project))
	if err != nil || !os.SameFile(boundary, after) {
		t.Fatalf("re-initialization replaced the boundary (before %v, after %v, err = %v)", boundary, after, err)
	}
	r := runProject(t, binary, project, "status", "--json")
	var status struct {
		Goal string `json:"goal"`
	}
	if err := json.Unmarshal([]byte(r.out), &status); err != nil || status.Goal != "Second" {
		t.Fatalf("status after re-initialization = %q (%v), want goal Second", r.out, err)
	}
}

// I01: a new boundary is protected as created, and a private existing one is
// reused rather than replaced.
func TestSecurityI01SafeBoundaryCreatedAndReused(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()

	t.Run("new_boundary", func(t *testing.T) {
		project := requireProjectDir(t, base)
		initProject(t, binary, project, "Protected")
		verifyNewBoundaryProtection(t, project)
		requireState(t, project)
		requireBoundaryEntries(t, project, "state.json")
	})

	if runtime.GOOS != "windows" {
		t.Run("existing_private_boundary", func(t *testing.T) {
			project := filepath.Join(base, "existing")
			if err := os.Mkdir(project, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
				t.Fatal(err)
			}
			boundary, err := os.Stat(boundaryPath(project))
			if err != nil {
				t.Fatal(err)
			}
			initProject(t, binary, project, "Reused")
			after, err := os.Stat(boundaryPath(project))
			if err != nil || !os.SameFile(boundary, after) {
				t.Fatalf("init replaced the existing boundary (before %v, after %v, err = %v)", boundary, after, err)
			}
			verifyNewBoundaryProtection(t, project)
		})
	}
}

// I02: init never overwrites an existing state, valid or not.
func TestSecurityI02ExistingStateNeverOverwritten(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	initProject(t, binary, project, "Original")
	requireSuccess(t, "add kept", runProject(t, binary, project, "add", "kept"))
	before := snapshotTree(t, project)
	requireRefusal(t, "init over a state", runProject(t, binary, project, "init", "Other"),
		"mandala: E_STATE_INVALID: state.json already exists in ", "\n")
	requireUnchangedTree(t, "existing state", project, before)

	t.Run("invalid_state", func(t *testing.T) {
		if err := os.WriteFile(statePath(project), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotTree(t, project)
		requireRefusal(t, "init over an invalid state", runProject(t, binary, project, "init", "Other"),
			"mandala: E_STATE_INVALID: state.json already exists in ", "\n")
		requireUnchangedTree(t, "invalid state", project, before)
	})
}

// I03: when the state cannot be published safely, init reports E_IO and
// leaves no state and no temporary file behind; once publication is possible
// again it succeeds. (The unavailability of the native no-replace publish
// primitives is covered by the init_publish and init_rename library tests.)
func TestSecurityI03UnavailablePublishReportsIO(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()
	project := requireProjectDir(t, base)
	if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
		t.Fatal(err)
	}
	makeBoundaryUnwritable(t, boundaryPath(project))
	defer makeBoundaryWritable(t, boundaryPath(project))
	requireRefusal(t, "init without a publishable boundary", runProject(t, binary, project, "init", "Blocked"),
		"mandala: E_IO: create temporary state: ", "\n")
	requireNoState(t, project)
	requireEmptyBoundary(t, project)
	makeBoundaryWritable(t, boundaryPath(project))
	initProject(t, binary, project, "Published")
	requireBoundaryEntries(t, project, "state.json")
}

// I04: init refuses a target it cannot trust before writing anything,
// including on a file system outside the supported set.
func TestSecurityI04UntrustedTargetRefusedBeforeWriting(t *testing.T) {
	binary := buildCLI(t)
	base := t.TempDir()

	t.Run("untrusted_boundary", func(t *testing.T) {
		project := requireProjectDir(t, base)
		if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
			t.Fatal(err)
		}
		makeBoundaryReadableByOthers(t, boundaryPath(project))
		defer makeBoundaryPrivate(t, boundaryPath(project))
		before := snapshotTree(t, base)
		protection := protectionSnapshot(t, boundaryPath(project))
		for _, command := range [][]string{{"init", "Refused"}, {"add", "refused"}, {"status"}, {"clean"}} {
			requireTrustRefusal(t, commandLabel(command), runProject(t, binary, project, command...), "state directory")
		}
		requireUnchangedTree(t, "untrusted boundary", base, before)
		requireSameProtection(t, boundaryPath(project), protection)
		makeBoundaryPrivate(t, boundaryPath(project))
		initProject(t, binary, project, "Trusted again")
	})

	outOfScopeFilesystemRefusal(t, binary)
}

// I05: a Git exclude rule is written only after the target is confirmed.
func TestSecurityI05GitExcludeNotRewrittenBeforeConfirmation(t *testing.T) {
	binary := buildCLI(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required for the Git exclude contract: %v", err)
	}
	base := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", base).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	info := filepath.Join(base, ".git", "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(info, "exclude")
	if err := os.WriteFile(exclude, []byte("local-notes/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := requireProjectDir(t, base)
	if err := os.Mkdir(boundaryPath(project), 0o700); err != nil {
		t.Fatal(err)
	}
	makeBoundaryReadableByOthers(t, boundaryPath(project))
	defer makeBoundaryPrivate(t, boundaryPath(project))
	protection := protectionSnapshot(t, boundaryPath(project))

	requireTrustRefusal(t, "init over an untrusted boundary in a repository", runProject(t, binary, project, "init", "Refused"), "state directory")
	if data, err := os.ReadFile(exclude); err != nil || string(data) != "local-notes/\n" {
		t.Fatalf("init rewrote the exclude file before confirming the target (%q, %v)", data, err)
	}
	requireNoState(t, project)
	requireSameProtection(t, boundaryPath(project), protection)

	makeBoundaryPrivate(t, boundaryPath(project))
	initProject(t, binary, project, "Confirmed")
	if data, err := os.ReadFile(exclude); err != nil || !strings.Contains(string(data), ".mandala/") {
		t.Fatalf("init did not establish the exclude rule after confirming the target (%q, %v)", data, err)
	}

	t.Run("git_metadata_protection", func(t *testing.T) {
		if err := os.WriteFile(exclude, []byte("local-notes/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		makeProjectRootUntrusted(t, info)
		defer makeProjectRootTrusted(t, info)
		other := filepath.Join(base, "fresh-project")
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}
		before := snapshotTree(t, base)
		requireRefusal(t, "init with unverified Git metadata", runProject(t, binary, other, "init", "Refused"),
			"mandala: E_IO: could not establish repository-local ignore for .mandala: update repository-local exclude: verify exclude directory protection: ", "\n")
		requireUnchangedTree(t, "unverified Git metadata", base, before)
	})
}
