package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// unixPlatform reports whether the Unix owner rules are compiled in. The list
// is the one of the unix build constraint.
func unixPlatform() bool {
	switch runtime.GOOS {
	case "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "linux", "netbsd", "openbsd", "solaris":
		return true
	}
	return false
}

// lexicallyInside reports whether dir is root or lies below it, by name.
func lexicallyInside(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))))
}

type anchorCase struct {
	path    string
	anchor  string
	rest    string
	refused bool
}

func TestOutputDirSplitAnchor(t *testing.T) {
	var cases []anchorCase
	switch runtime.GOOS {
	case "windows":
		cases = []anchorCase{
			{path: `C:\`, anchor: `C:\`},
			{path: `C:\Users`, anchor: `C:\`, rest: `Users`},
			{path: `C:\Users\runner\evidence-parent`, anchor: `C:\`, rest: `Users\runner\evidence-parent`},
			{path: `\\server\share\`, anchor: `\\server\share\`},
			{path: `\\server\share\parent`, anchor: `\\server\share\`, rest: `parent`},
			{path: `\\.\C:\parent`, refused: true},               // device form of a drive root
			{path: `\\?\C:\parent`, refused: true},               // device form of a drive root
			{path: `\\?\UNC\server\share\parent`, refused: true}, // device form of a share root
			{path: `C:parent`, refused: true},                    // relative to the current directory of the drive
			{path: `\parent`, refused: true},                     // rooted on the current drive
			{path: `parent`, refused: true},
		}
	default:
		cases = []anchorCase{
			{path: "/", anchor: "/"},
			{path: "/tmp", anchor: "/", rest: "tmp"},
			{path: "/private/var/folders/parent", anchor: "/", rest: "private/var/folders/parent"},
			{path: "relative/parent", refused: true},
			{path: "", refused: true},
		}
	}
	for _, tc := range cases {
		anchor, rest, err := splitOutputParent(tc.path)
		if tc.refused {
			if !errors.Is(err, errUnsupportedPathForm) {
				t.Errorf("splitOutputParent(%q) = (%q, %q, %v), want the unsupported path form", tc.path, anchor, rest, err)
			}
			continue
		}
		if err != nil || anchor != tc.anchor || rest != tc.rest {
			t.Errorf("splitOutputParent(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.path, anchor, rest, err, tc.anchor, tc.rest)
		}
	}
}

func TestWalkOutputParent(t *testing.T) {
	base := reproResolvedTempDir(t)
	anchor, _, err := splitOutputParent(base)
	if err != nil {
		t.Fatalf("the test directory %s has no anchor: %v", base, err)
	}

	t.Run("anchor only", func(t *testing.T) {
		var levels []int
		root, err := walkOutputParent(anchor, func(level int, _ *os.Root, fi os.FileInfo) error {
			if !fi.IsDir() {
				t.Errorf("the anchor is reported as %v, want a directory", fi.Mode())
			}
			levels = append(levels, level)
			return nil
		})
		if err != nil {
			t.Fatalf("walk the anchor: %v", err)
		}
		defer root.Close()
		if len(levels) != 1 || levels[0] != 0 {
			t.Fatalf("levels visited: %v, want [0]", levels)
		}
	})

	t.Run("every level is reported from an opened handle", func(t *testing.T) {
		deep := reproDir(t, reproDir(t, reproDir(t, base, "a"), "b"), "c")
		_, rest, _ := splitOutputParent(deep)
		names := []string{}
		if rest != "" {
			names = strings.Split(rest, string(os.PathSeparator))
		}
		var seen []os.FileInfo
		root, err := walkOutputParent(deep, func(level int, _ *os.Root, fi os.FileInfo) error {
			if level != len(seen) {
				t.Fatalf("level %d visited after %d levels", level, len(seen))
			}
			if !fi.IsDir() {
				t.Fatalf("level %d is reported as %v, want a directory", level, fi.Mode())
			}
			seen = append(seen, fi)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", deep, err)
		}
		defer root.Close()
		if len(seen) != len(names)+1 {
			t.Fatalf("%d levels visited for the anchor and %d components", len(seen), len(names))
		}
		// Every reported identity is the directory of its path, and the returned root is the last level.
		at := anchor
		for n, fi := range seen {
			if n > 0 {
				at = filepath.Join(at, names[n-1])
			}
			stated, err := os.Lstat(at)
			if err != nil {
				t.Fatalf("lstat %s: %v", at, err)
			}
			if !os.SameFile(stated, fi) {
				t.Fatalf("level %d is not the directory %s", n, at)
			}
		}
		opened, err := root.Stat(".")
		if err != nil {
			t.Fatalf("stat the returned root: %v", err)
		}
		if !os.SameFile(opened, seen[len(seen)-1]) {
			t.Fatal("the returned root is not the last level of the walk")
		}
	})

	t.Run("missing component is refused", func(t *testing.T) {
		before, countable := openDescriptorCount(t)
		_, err := walkOutputParent(filepath.Join(base, "missing", "parent"), func(int, *os.Root, os.FileInfo) error { return nil })
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("walk a path with a missing component: %v, want not-exist", err)
		}
		assertNoDescriptorLeak(t, before, countable)
	})

	t.Run("link component is refused", func(t *testing.T) {
		target := reproDir(t, base, "target")
		link := filepath.Join(base, "link")
		reproSymlink(t, target, link)
		before, countable := openDescriptorCount(t)
		_, err := walkOutputParent(filepath.Join(link, "parent"), func(int, *os.Root, os.FileInfo) error { return nil })
		if !errors.Is(err, errNotRealDirectory) {
			t.Fatalf("walk a path through a link: %v, want the refusal of a link", err)
		}
		assertNoDescriptorLeak(t, before, countable)
	})

	t.Run("visitor failure closes every level", func(t *testing.T) {
		errStop := errors.New("stop the walk")
		before, countable := openDescriptorCount(t)
		_, err := walkOutputParent(base, func(level int, _ *os.Root, _ os.FileInfo) error {
			if level == 1 {
				return errStop
			}
			return nil
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("walk stopped by the visitor: %v, want %v", err, errStop)
		}
		assertNoDescriptorLeak(t, before, countable)
	})
}

func TestOutputDirEstablishedAndClosed(t *testing.T) {
	root, parent, out := reproOutputDir(t)
	if root == "" || parent != out.parentPath {
		t.Fatalf("the output parent is %s, want the one that was asked for (%s)", out.parentPath, parent)
	}
	if out.path != filepath.Join(out.parentPath, out.base) || out.base != "evidence" {
		t.Fatalf("the published path is %q (%q below %q)", out.path, out.base, out.parentPath)
	}
	_, rest, _ := splitOutputParent(out.parentPath)
	want := 1 // the anchor
	if rest != "" {
		want += len(strings.Split(rest, string(os.PathSeparator)))
	}
	if len(out.chain) != want {
		t.Fatalf("%d levels recorded for the anchor and %q below it", len(out.chain), rest)
	}

	// The pinned identities are the directories at the published path, taken from the handles.
	fromChild, err := out.child.Stat(".")
	if err != nil {
		t.Fatalf("stat the evidence directory through its handle: %v", err)
	}
	entry, err := out.parent.Lstat(out.base)
	if err != nil {
		t.Fatalf("lstat %s through the parent handle: %v", out.base, err)
	}
	if !entry.IsDir() || !os.SameFile(fromChild, out.childID) || !os.SameFile(entry, out.childID) {
		t.Fatal("the recorded identity of the evidence directory is not the directory at the published path")
	}
	stated, err := os.Lstat(out.path)
	if err != nil {
		t.Fatalf("lstat %s: %v", out.path, err)
	}
	if !os.SameFile(stated, out.childID) {
		t.Fatal("the evidence directory at the published path is not the pinned one")
	}

	out.verify()
	if out.bindingErr != nil {
		t.Fatalf("the binding was reported as lost while the published path is unchanged: %v", out.bindingErr)
	}

	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// The evidence directory is closed first, then its parent; both are closed.
	if _, err := out.child.Stat("."); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the evidence directory is still open after Close: %v", err)
	}
	if _, err := out.parent.Lstat(out.base); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the output parent is still open after Close: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("a second Close: %v", err)
	}
}

// The creation handle and the selected entry name different real directories.
// This tests the identity comparison even when the OS denies a held rename.
func TestOutputDirRetainedCreationIdentity(t *testing.T) {
	base := reproResolvedTempDir(t)
	created := reproDir(t, base, "created")
	decoy := reproDir(t, base, "decoy")
	reproSentinelFile(t, decoy)
	before := reproSnapshot(t, base)

	parent, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	creationHandle, err := parent.Open("created")
	if err != nil {
		t.Fatal(err)
	}
	defer creationHandle.Close()

	out := &outputDir{path: decoy, base: "decoy", parent: parent}
	if err := out.openRetainedChild(creationHandle); err == nil || err.Error() != out.errChanged().Error() {
		if out.child != nil {
			out.child.Close()
		}
		t.Fatalf("establishment accepted or misdiagnosed a distinct directory: %v", err)
	}
	if out.child != nil {
		t.Fatal("setup retained a child after refusing its identity")
	}
	reproAssertUntouched(t, base, before, "a mismatched creation handle permits no writes")

	out.path, out.base = created, "created"
	if err := out.openRetainedChild(creationHandle); err != nil {
		t.Fatalf("the matching entry was refused: %v", err)
	}
	defer out.child.Close()
}

func TestOutputDirRejectsChildReplacedAfterMkdir(t *testing.T) {
	requireACLVerifier(t)
	errHook := errors.New("injected afterMkdir failure")
	cases := []struct {
		name string
		swap func(t *testing.T, outPath, created, decoy string) error
	}{
		{"link", func(t *testing.T, outPath, created, decoy string) error {
			if err := reproMoveDir(t, outPath, created); err != nil {
				return err
			}
			reproSymlink(t, decoy, outPath)
			return nil
		}},
		{"real 0777 directory", func(t *testing.T, outPath, created, decoy string) error {
			if err := reproMoveDir(t, outPath, created); err != nil {
				return err
			}
			if err := os.Mkdir(outPath, 0o777); err != nil {
				return err
			}
			return os.Chmod(outPath, 0o777)
		}},
		{"hook failure", func(t *testing.T, outPath, created, decoy string) error { return errHook }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := reproResolvedTempDir(t)
			repo := reproDir(t, base, "source-root")
			parent := reproDir(t, base, "parent")
			outPath := filepath.Join(parent, "evidence")
			created := filepath.Join(parent, "evidence-created-by-the-run")
			decoy := reproDir(t, base, "decoy")
			reproSentinelFile(t, decoy)
			before := reproSnapshot(t, decoy)
			descriptors, countable := openDescriptorCount(t)

			var heldParent *os.Root
			_, err := establishOutputDir(outPath, repo, outputSetupHooks{afterMkdir: func(p *os.Root, name string) error {
				if name != "evidence" {
					t.Errorf("the hook was called for %q, want the evidence directory", name)
				}
				heldParent = p
				return tc.swap(t, outPath, created, decoy)
			}})
			if err == nil {
				t.Fatalf("setup accepted the evidence directory after: %s", tc.name)
			}
			if errors.Is(err, errReproSharingDenied) {
				if heldParent == nil {
					t.Fatal("the afterMkdir hook did not run")
				}
				if _, err := heldParent.Lstat("evidence"); !errors.Is(err, os.ErrClosed) {
					t.Fatalf("the output parent is still open after the refusal: %v", err)
				}
				if err := os.Rename(outPath, created); err != nil {
					t.Fatalf("the same rename failed without a held handle: %v", err)
				}
				entries, err := os.ReadDir(created)
				if err != nil || len(entries) != 0 {
					t.Fatalf("the creation handle's directory has %d entries (%v), want none", len(entries), err)
				}
				reproAssertUntouched(t, decoy, before, "a sharing violation during setup permits no writes")
				return
			}
			if tc.name == "hook failure" {
				if !errors.Is(err, errHook) {
					t.Fatalf("the hook failure was not returned as it was: %v", err)
				}
			} else {
				want := fmt.Sprintf("-output %s changed while it was being created; no evidence was written", outPath)
				if err.Error() != want {
					t.Fatalf("refusal\n got: %s\nwant: %s", err, want)
				}
			}
			if heldParent == nil {
				t.Fatal("the afterMkdir hook did not run")
			}
			if _, err := heldParent.Lstat("evidence"); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("the output parent is still open after the refusal: %v", err)
			}
			assertNoDescriptorLeak(t, descriptors, countable)
			// Nothing was written into the foreign entry, and nothing was deleted by name.
			reproAssertUntouched(t, decoy, before, "a replaced evidence directory is refused before any evidence byte")
			var remains string
			if tc.name == "hook failure" {
				remains = outPath
			} else {
				remains = created
				if entry, err := os.Lstat(outPath); err != nil || entry.IsDir() && tc.name == "link" {
					t.Fatalf("the replaced entry at %s: %v (%v)", outPath, entry, err)
				}
			}
			entries, err := os.ReadDir(remains)
			if err != nil || len(entries) != 0 {
				t.Fatalf("the directory the run created (%s) has %d entries (%v), want none", remains, len(entries), err)
			}
		})
	}
}

func TestOutputDirRejectsSourceInsideParent(t *testing.T) {
	requireACLVerifier(t)
	t.Run("source root cannot be opened", func(t *testing.T) {
		base := reproResolvedTempDir(t)
		repo := reproDir(t, base, "source-root")
		parent := reproDir(t, base, "parent")
		out := filepath.Join(parent, "evidence")
		before := reproSnapshot(t, parent)
		_, err := establishOutputDir(out, repo, outputSetupHooks{beforeParentWalk: func(string) error {
			return os.Remove(repo)
		}})
		if !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "cannot verify the source root: ") {
			t.Fatalf("refusal %v, want the source root that cannot be verified", err)
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the evidence directory was created although the source root could not be verified: %v", err)
		}
		reproAssertUntouched(t, parent, before, "nothing is created before the source identity is verified")
	})

	// One directory under two names: on storage that ignores the case of
	// names, the source root is also reachable through the other spelling.
	// No unprivileged fixture exists for this on case-sensitive storage.
	t.Run("the output parent is the source root under another name", func(t *testing.T) {
		base := reproResolvedTempDir(t)
		repo := reproDir(t, base, "SOURCE-ROOT")
		spelled := filepath.Join(base, "source-root")
		if _, err := os.Lstat(spelled); err != nil {
			t.Skipf("the storage is case-sensitive, so the source root has no second name here: %v", err)
		}
		resolved, err := filepath.EvalSymlinks(spelled)
		if err != nil {
			t.Fatalf("resolve %s: %v", spelled, err)
		}
		if lexicallyInside(repo, resolved) {
			t.Skip("the storage answers with the canonical name, so the output is refused by name already")
		}
		before := reproSnapshot(t, repo)
		out := filepath.Join(spelled, "evidence")
		_, err = createOutputDir(out, repo)
		want := fmt.Sprintf("-output %s is inside the source root %s; evidence must be written outside it", filepath.Join(resolved, "evidence"), repo)
		if err == nil || err.Error() != want {
			t.Fatalf("refusal\n got: %v\nwant: %s", err, want)
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the evidence directory was created inside the source root: %v", err)
		}
		reproAssertUntouched(t, repo, before, "an output parent that is the source root is refused before anything is created")
	})
}

func TestOutputDirSetupClosesHandlesOnFailure(t *testing.T) {
	requireACLVerifier(t)
	errHook := errors.New("injected hook failure")
	type fixture struct {
		base, repo, parent, out string
		heldParent              *os.Root // the parent handle, when the failure is at or after the afterMkdir hook
		before                  string   // snapshot the case takes of an entry that must survive the refusal
	}
	type failure struct {
		name string
		unix bool // needs permission bits
		late bool // fails at or after the afterMkdir hook
		kept bool // an entry is at the output path before the refusal and must stay
		gone bool // the case itself removes the output parent before the walk
		run  func(t *testing.T, f *fixture) error
	}
	cases := []failure{
		{"output parent does not exist", false, false, false, false, func(t *testing.T, f *fixture) error {
			_, err := createOutputDir(filepath.Join(f.base, "missing", "evidence"), f.repo)
			if err == nil || !strings.HasPrefix(err.Error(), "output parent must already exist: ") {
				t.Fatalf("refusal %v, want the missing output parent", err)
			}
			return err
		}},
		{"walk is refused by a hook", false, false, false, false, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{beforeParentWalk: func(string) error { return errHook }})
			if !errors.Is(err, errHook) {
				t.Fatalf("refusal %v, want the hook failure", err)
			}
			return err
		}},
		{"output is inside the source root", false, false, false, false, func(t *testing.T, f *fixture) error {
			_, err := createOutputDir(filepath.Join(f.repo, "evidence"), f.repo)
			if err == nil || !strings.Contains(err.Error(), "is inside the source root ") {
				t.Fatalf("refusal %v, want the inside-source refusal", err)
			}
			return err
		}},
		{"parent disappears before the walk", false, false, false, true, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{beforeParentWalk: func(string) error { return os.Remove(f.parent) }})
			if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("-output parent %s is not a trusted directory: ", f.parent)) {
				t.Fatalf("refusal %v, want the untrusted output parent", err)
			}
			return err
		}},
		{"source root cannot be opened", false, false, false, false, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{beforeParentWalk: func(string) error { return os.Remove(f.repo) }})
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("refusal %v, want the source root that cannot be verified", err)
			}
			return err
		}},
		{"output already exists", false, false, true, false, func(t *testing.T, f *fixture) error {
			if err := os.Mkdir(f.out, 0o755); err != nil {
				t.Fatal(err)
			}
			reproSentinelFile(t, f.out)
			f.before = reproSnapshot(t, f.out)
			_, err := createOutputDir(f.out, f.repo)
			want := fmt.Sprintf("-output %s already exists; earlier evidence is never overwritten, choose a new unique directory", f.out)
			if err == nil || err.Error() != want {
				t.Fatalf("refusal %v, want the already-exists refusal", err)
			}
			return err
		}},
		{"afterMkdir hook fails", false, true, false, false, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{afterMkdir: func(p *os.Root, _ string) error {
				f.heldParent = p
				return errHook
			}})
			if !errors.Is(err, errHook) {
				t.Fatalf("refusal %v, want the hook failure", err)
			}
			return err
		}},
		{"evidence directory replaced by a link", false, true, false, false, func(t *testing.T, f *fixture) error {
			decoy := reproDir(t, f.base, "decoy")
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{afterMkdir: func(p *os.Root, _ string) error {
				f.heldParent = p
				if err := os.Rename(f.out, f.out+"-created"); err != nil {
					return err
				}
				reproSymlink(t, decoy, f.out)
				return nil
			}})
			if err == nil || !strings.Contains(err.Error(), "changed while it was being created; no evidence was written") {
				t.Fatalf("refusal %v, want the changed-while-creating refusal", err)
			}
			return err
		}},
		{"evidence directory replaced by a directory", false, true, false, false, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{afterMkdir: func(p *os.Root, _ string) error {
				f.heldParent = p
				if err := os.Rename(f.out, f.out+"-created"); err != nil {
					return err
				}
				return os.Mkdir(f.out, 0o777)
			}})
			if err == nil || !strings.Contains(err.Error(), "changed while it was being created; no evidence was written") {
				t.Fatalf("refusal %v, want the changed-while-creating refusal", err)
			}
			return err
		}},
		{"evidence directory is not private", true, true, false, false, func(t *testing.T, f *fixture) error {
			_, err := establishOutputDir(f.out, f.repo, outputSetupHooks{afterMkdir: func(p *os.Root, _ string) error {
				f.heldParent = p
				return os.Chmod(f.out, 0o750)
			}})
			if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("-output %s could not be verified as a private directory created by this run: ", f.out)) {
				t.Fatalf("refusal %v, want the private-directory refusal", err)
			}
			return err
		}},
		{"ancestor is not trusted", true, false, false, false, func(t *testing.T, f *fixture) error {
			if err := os.Chmod(f.base, 0o777); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(f.base, 0o755) })
			_, err := createOutputDir(f.out, f.repo)
			if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("-output parent %s is not a trusted directory: ", f.parent)) {
				t.Fatalf("refusal %v, want the untrusted output parent", err)
			}
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unix && !unixPlatform() {
				t.Skip("the rule of this platform does not read permission bits")
			}
			base := reproResolvedTempDir(t)
			parent := reproDir(t, base, "parent")
			f := &fixture{
				base:   base,
				repo:   reproDir(t, base, "source-root"),
				parent: parent,
				out:    filepath.Join(parent, "evidence"),
			}
			beforeParent := reproSnapshot(t, f.parent)
			descriptors, countable := openDescriptorCount(t)

			err := tc.run(t, f)
			if err == nil {
				t.Fatal("setup succeeded although it had to fail")
			}
			assertNoDescriptorLeak(t, descriptors, countable)
			if !countable {
				t.Log("this platform does not report open descriptors: the closure of the handles is not observed")
			}
			if tc.late {
				if f.heldParent == nil {
					t.Fatal("the afterMkdir hook did not run")
				}
				if _, err := f.heldParent.Lstat("evidence"); !errors.Is(err, os.ErrClosed) {
					t.Fatalf("the output parent is still open after the refusal: %v", err)
				}
			}
			switch {
			case tc.gone:
				// The case itself removed the output parent: nothing is left to look at.
			case tc.kept:
				// The entry that was there is neither reused nor deleted by name.
				reproAssertUntouched(t, f.out, f.before, "a refused setup never writes into an entry it did not create")
			case tc.late:
				// Nothing is deleted by name: the entry made before the refusal stays.
				if _, err := os.Lstat(f.out); err != nil {
					t.Fatalf("the entry at the output path is gone after the refusal: %v", err)
				}
			default:
				if _, err := os.Lstat(f.out); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("the evidence directory was created although setup failed: %v", err)
				}
				reproAssertUntouched(t, f.parent, beforeParent, "nothing is written into the output parent before the evidence directory is established")
			}
		})
	}
}
