package mandala

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// trustRole names what a held directory is to the selected project, and so
// which principals may update it. The rules are those of the safety design's
// permission table: an ancestor may be updated by root and the effective user
// alone, the project root belongs to the effective user, and the state
// directory belongs to the effective user and denies every other principal
// access.
type trustRole int

const (
	trustAncestor trustRole = iota
	trustAnchor
	trustProject
	trustBoundary
)

func (r trustRole) String() string {
	switch r {
	case trustProject:
		return "project directory"
	case trustBoundary:
		return "state directory"
	default:
		return "ancestor directory"
	}
}

// verifyHeldDirectory verifies the directory an operational root holds,
// through a handle opened by that root and never by its path: the file system
// it is on, its owner, its access rules for the role, and its ACL. A
// directory whose protection cannot be proven is refused as E_STATE_INVALID.
func verifyHeldDirectory(root *os.Root, role trustRole) error {
	if err := checkHeldDirectory(root, role); err != nil {
		return untrustedDirectory(root.Name(), role, err)
	}
	return nil
}

func checkHeldDirectory(root *os.Root, role trustRole) error {
	f, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("cannot open it for verification: %w", err)
	}
	defer f.Close()
	return verifyDirectoryTrust(f, root.Name(), role)
}

// verifyHeldState verifies the state file through the handle it was read by:
// the effective user owns it, it is a regular file with a single link, and no
// other principal can write it.
func verifyHeldState(f *os.File) error {
	if err := verifyStateTrust(f); err != nil {
		return untrustedState(err)
	}
	return nil
}

// untrustedDirectory refuses a directory whose protection cannot be proven.
func untrustedDirectory(path string, role trustRole, reason error) error {
	return problem("E_STATE_INVALID", "%s %q cannot be trusted: %v", role, path, reason)
}

// untrustedState refuses the state file.
func untrustedState(reason error) error {
	return problem("E_STATE_INVALID", "state.json cannot be trusted: %v", reason)
}

// verifyProjectTrust verifies the selected project root and every directory
// between it and the file system anchor, each while it is held. The walk
// proves on the way, as the search does, that every parent still contains the
// directory the child was reached through.
func (p *project) verifyProjectTrust() error {
	if err := verifyHeldDirectory(p.proj, trustProject); err != nil {
		return err
	}
	level := &searchLevel{path: p.root, root: p.proj, borrowed: true}
	for filepath.Dir(level.path) != level.path {
		next, err := level.parent("inspect ancestor project", "inspect ancestor project")
		if !level.borrowed {
			level.release()
		}
		if err != nil {
			return selectionFailure(err)
		}
		level = next
		if err := verifyHeldDirectory(level.root, trustAncestor); err != nil {
			level.release()
			return err
		}
	}
	if !level.borrowed {
		level.release()
	}
	return nil
}

// observeProtectedProjectPath walks the spelling supplied by the caller from
// the filesystem anchor. Each parent must be protected before its entries
// are consulted. A Unix link is read through that parent and its target is
// traversed by the same rules. Windows reparse points are refused.
func observeProtectedProjectPath(path string, expected os.FileInfo, relative string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(path) {
		// A named path supplied by an internal caller can be relative on Unix.
		// The Windows command validates its path form before selection.
		if runtime.GOOS == "windows" {
			return "", nil, problem("E_STATE_INVALID", "project path %q must be a fully qualified local drive path", path)
		}
		cwd, err := os.Getwd()
		if err != nil {
			return "", nil, fmt.Errorf("resolve project path: %w", err)
		}
		path = cwd + string(filepath.Separator) + path
	}
	volume := filepath.VolumeName(path)
	anchor := volume + string(filepath.Separator)
	if runtime.GOOS == "windows" && (len(volume) != 2 || volume[1] != ':') {
		return "", nil, untrustedDirectory(path, trustAncestor, fmt.Errorf("only fully qualified local drive paths are supported"))
	}

	type heldDirectory struct {
		path string
		root *os.Root
	}
	root, err := openSelectionRoot(nil, anchor)
	if err != nil {
		return "", nil, untrustedDirectory(anchor, trustAncestor, err)
	}
	held := []heldDirectory{{path: anchor, root: root}}
	defer func() {
		for _, dir := range held {
			dir.root.Close()
		}
	}()
	parts := splitProjectPath(path[len(volume):])
	if expected != nil {
		// The empty component marks where the walk must reach the process
		// CWD before following any relative override through its held root.
		parts = append(parts, "")
		parts = append(parts, splitProjectPath(relative)...)
	}
	links := 0
	for len(parts) != 0 {
		parent := held[len(held)-1]
		name := parts[0]
		parts = parts[1:]
		if name == "" {
			observed, err := parent.root.Stat(".")
			if err != nil || !os.SameFile(expected, observed) {
				return "", nil, errSelectionChanged
			}
			continue
		}
		role := trustAncestor
		if len(held) == 1 {
			role = trustAnchor
		}
		if err := verifyHeldDirectory(parent.root, role); err != nil {
			return "", nil, err
		}
		if name == "." {
			continue
		}
		if name == ".." {
			if len(held) > 1 {
				parent.root.Close()
				held = held[:len(held)-1]
			}
			continue
		}

		childPath := filepath.Join(parent.path, name)
		entry, err := parent.root.Lstat(name)
		if err != nil {
			return "", nil, fmt.Errorf("resolve project path: %w", err)
		}
		if runtime.GOOS != "windows" && entry.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 255 {
				return "", nil, untrustedDirectory(childPath, trustAncestor, fmt.Errorf("too many symbolic links"))
			}
			target, err := parent.root.Readlink(name)
			if err != nil {
				return "", nil, untrustedDirectory(childPath, trustAncestor, err)
			}
			if filepath.IsAbs(target) {
				for _, dir := range held[1:] {
					dir.root.Close()
				}
				held = held[:1]
			}
			parts = append(splitProjectPath(target), parts...)
			continue
		}
		if entry.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || isProjectPathReparsePoint(entry) {
			return "", nil, untrustedDirectory(childPath, trustAncestor, fmt.Errorf("links and reparse points are unsupported on this path"))
		}
		if !entry.IsDir() {
			return "", nil, problem("E_USAGE", "project path %q is not a directory", childPath)
		}
		child, err := openSelectionRoot(parent.root, name)
		if errors.Is(err, fs.ErrPermission) {
			return "", nil, problem("E_STATE_INVALID", "%s cannot be held for verification: %v", childPath,
				&os.PathError{Op: "open", Path: childPath, Err: fs.ErrPermission})
		}
		if err != nil {
			return "", nil, untrustedDirectory(childPath, trustAncestor, err)
		}
		held = append(held, heldDirectory{path: childPath, root: child})
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(entry, opened) {
			return "", nil, errSelectionChanged
		}
	}
	last := held[len(held)-1]
	if len(held) == 1 {
		if err := verifyHeldDirectory(last.root, trustAnchor); err != nil {
			return "", nil, err
		}
	}
	info, err := last.root.Stat(".")
	if err != nil {
		return "", nil, err
	}
	name, err := observedDirectoryName(last.root, last.path)
	if err != nil {
		return "", nil, untrustedDirectory(last.path, trustAncestor, err)
	}
	return name, info, nil
}

func splitProjectPath(path string) []string {
	return strings.FieldsFunc(path, func(c rune) bool {
		return c == '/' || (runtime.GOOS == "windows" && c == '\\')
	})
}

var isProjectPathReparsePoint = func(os.FileInfo) bool { return false }

var observedDirectoryName = func(_ *os.Root, path string) (string, error) { return path, nil }
