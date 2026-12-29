package mandala

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const maxStateBytes = 1 << 20

type wireState struct {
	SchemaVersion *int        `json:"schema_version"`
	Goal          *string     `json:"goal"`
	Cells         *[]wireCell `json:"cells"`
}

type wireCell struct {
	ID       *string `json:"id"`
	Parent   *string `json:"parent"`
	Status   *Status `json:"status"`
	Required *bool   `json:"required"`
}

// Load reads the state of the project at the exact root. It is the one-shot
// selection of a project for a read: the project and its state directory are
// acquired, verified and released inside, and only the state is returned.
// Load needs an operational root: a directory that can only be searched
// keeps the ordinary open failure, whatever its .mandala entry means.
func Load(root string) (State, error) {
	p, err := selectCandidateProject(root)
	if err != nil {
		return State{}, selectionFailure(err)
	}
	defer p.Close()
	if err := p.acquireStateDirectory(); err != nil {
		return State{}, err
	}
	return p.load()
}

// Test seam: openStateFile is the data open that runs after the state.json
// type check, so tests can replace the file in between. It defaults to the
// real open, which on Unix does not wait at the FIFO rendezvous.
var openStateFile = func(dir *os.Root) (*os.File, error) {
	return openRootedNoBlock(dir, "state.json")
}

// createTemporaryState creates the exclusive temporary file the state is
// written to before publication. Windows replaces it with a native creation
// that names the owner and protection explicitly, so that the published state
// is owned by the effective user whatever the token's default owner is.
var createTemporaryState = func(dir *os.Root, name string) (*os.File, error) {
	return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}

func loadFromDirectory(dir *os.Root) (State, error) {
	info, err := dir.Lstat("state.json")
	if errors.Is(err, os.ErrNotExist) {
		return State{}, problem("E_NO_PROJECT", "state.json is missing in %q", dir.Name())
	}
	if err != nil {
		return State{}, fmt.Errorf("inspect state: %w", err)
	}
	if !info.Mode().IsRegular() {
		return State{}, problem("E_STATE_INVALID", "state.json in %q is not a regular file", dir.Name())
	}
	if info.Size() > maxStateBytes {
		return State{}, problem("E_STATE_INVALID", "state exceeds 1 MiB")
	}
	f, err := openStateFile(dir)
	if err != nil {
		return State{}, fmt.Errorf("open state: %w", err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return State{}, fmt.Errorf("inspect opened state: %w", err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return State{}, problem("E_STATE_INVALID", "state.json changed while opening")
	}
	// The state is trusted only when the handle it was opened by proves
	// that no other principal owns, links or can write it.
	if err := verifyHeldState(f); err != nil {
		return State{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return State{}, fmt.Errorf("read state: %w", err)
	}
	if len(data) > maxStateBytes || !utf8.Valid(data) {
		return State{}, problem("E_STATE_INVALID", "state is oversized or not UTF-8")
	}
	var raw wireState
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return State{}, problem("E_STATE_INVALID", "invalid JSON: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return State{}, problem("E_STATE_INVALID", "state contains trailing JSON")
	}
	if err := checkUniqueJSONKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return State{}, problem("E_STATE_INVALID", "invalid JSON: %v", err)
	}
	if raw.SchemaVersion == nil || raw.Goal == nil || raw.Cells == nil {
		return State{}, problem("E_STATE_INVALID", "state is missing a required field")
	}
	s := State{SchemaVersion: *raw.SchemaVersion, Goal: *raw.Goal, Cells: make([]Cell, 0, len(*raw.Cells))}
	for i, cell := range *raw.Cells {
		if cell.ID == nil || cell.Parent == nil || cell.Status == nil || cell.Required == nil {
			return State{}, problem("E_STATE_INVALID", "cell %d is missing a required field", i)
		}
		s.Cells = append(s.Cells, Cell{ID: *cell.ID, Parent: *cell.Parent, Status: *cell.Status, Required: *cell.Required})
	}
	if err := s.Validate(); err != nil {
		return State{}, err
	}
	return s, nil
}

func checkUniqueJSONKeys(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("expected JSON field name")
			}
			switch key {
			case "schema_version", "goal", "cells", "id", "parent", "status", "required":
			default:
				return fmt.Errorf("unknown or noncanonical JSON field %q", key)
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON field %q", key)
			}
			seen[key] = true
			if err := checkUniqueJSONKeys(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkUniqueJSONKeys(decoder); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
	_, err = decoder.Token()
	return err
}

// project is the handle pair one read-modify-write command keeps from load
// through save: the project directory object and the .mandala state directory
// object inside it that the command read. A handle follows the directory
// object it opened, so a write through it lands in the directory that was
// read, even when the published path is renamed away or rebound meanwhile.
type project struct {
	root   string
	proj   *os.Root
	dir    *os.Root // nil until the state directory is acquired
	closed bool
}

// saveState is the single save seam of add, mark, done and batch apply. Tests
// replace it to count saves and to act between load and save.
var saveState = (*project).save

// Test seam: confirmState is the save-time confirmation of save. Tests wrap it
// to act after the confirmation passed and before the publication.
var confirmState = (*project).confirm

// stateBoundary observes the .mandala entry of the project root once, through
// the root and without following a link at the entry. An absent entry is the
// ordinary absence of a project state directory, and an entry that is not a
// plain directory is an invalid boundary. The observation is what the state
// directory acquired for the entry must match.
func (p *project) stateBoundary() (os.FileInfo, error) {
	info, err := p.proj.Lstat(".mandala")
	if errors.Is(err, os.ErrNotExist) {
		return nil, problem("E_NO_PROJECT", "project directory %q is missing", filepath.Join(p.root, ".mandala"))
	}
	if err != nil {
		return nil, fmt.Errorf("inspect project directory: %w", err)
	}
	if !isPlainDirectory(info) {
		return nil, problem("E_STATE_INVALID", "%q is not a regular directory", filepath.Join(p.root, ".mandala"))
	}
	return info, nil
}

// openStateDirectory acquires the state directory for entry, the rooted
// observation of the .mandala entry that the caller selected on, and attaches
// it to p. The root that the selection seam opens for the entry must be that
// entry. From here on the held root is the identity of the state directory.
// On error nothing is attached.
func (p *project) openStateDirectory(entry os.FileInfo) error {
	dir, err := openSelectionRoot(p.proj, ".mandala")
	if err != nil {
		return fmt.Errorf("open project state directory: %w", err)
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(entry, opened) {
		dir.Close()
		return problem("E_STATE_INVALID", "project directory changed while opening")
	}
	// From here on the held root is the identity of the state directory, and
	// its protection is verified through that root before anything in it is
	// read or written.
	if err := verifyHeldDirectory(dir, trustBoundary); err != nil {
		dir.Close()
		return err
	}
	p.dir = dir
	return nil
}

// acquireStateDirectory observes the boundary of p and acquires the state
// directory for that observation.
func (p *project) acquireStateDirectory() error {
	entry, err := p.stateBoundary()
	if err != nil {
		return err
	}
	return p.openStateDirectory(entry)
}

// load reads the state from the directory this project opened.
func (p *project) load() (State, error) {
	return loadFromDirectory(p.dir)
}

// save writes s into the state directory this project opened. It first
// confirms that the published project path still leads to the two directory
// objects held by p. When it does not, nothing is written and the command
// refuses with E_STATE_INVALID.
func (p *project) save(s State) error {
	if err := confirmState(p); err != nil {
		return err
	}
	return writeState(p.dir, s, nil)
}

// confirm is the save-time check of the project identity. The published
// project path is opened once more; its .mandala entry must be a real
// directory, the same file as the state directory held by p, and the project
// directory reached by the path must be the same file as the project
// directory held by p. Every stat must succeed. This is an observation at one
// moment, not a lock: a replacement after this check is not detected.
func (p *project) confirm() error {
	published, err := os.OpenRoot(p.root)
	if err != nil {
		return p.unconfirmed()
	}
	defer published.Close()
	entry, entryErr := published.Lstat(".mandala")
	pinned, pinnedErr := p.dir.Stat(".")
	reached, reachedErr := published.Stat(".")
	opened, openedErr := p.proj.Stat(".")
	if entryErr != nil || pinnedErr != nil || reachedErr != nil || openedErr != nil ||
		!entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 ||
		!os.SameFile(entry, pinned) || !os.SameFile(reached, opened) {
		return p.unconfirmed()
	}
	return nil
}

func (p *project) unconfirmed() error {
	return problem("E_STATE_INVALID", "project state directory %q can no longer be confirmed as the state directory read by this command; nothing was written", filepath.Join(p.root, ".mandala"))
}

// Close releases the handles p holds, the state directory first. A project
// that never acquired a state directory releases its project directory alone.
// It is idempotent, so the single owner can defer it and still close early.
func (p *project) Close() error {
	if p.closed {
		return nil
	}
	p.closed = true
	var dirErr, projErr error
	if p.dir != nil {
		dirErr = p.dir.Close()
	}
	if p.proj != nil {
		projErr = p.proj.Close()
	}
	return errors.Join(dirErr, projErr)
}

func writeState(dir *os.Root, s State, init *initHooks) error {
	if err := s.Validate(); err != nil {
		return err
	}
	s.Cells = s.SortedCells()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxStateBytes {
		return problem("E_STATE_INVALID", "state exceeds 1 MiB")
	}
	info, err := dir.Lstat("state.json")
	if init == nil {
		if errors.Is(err, os.ErrNotExist) {
			return problem("E_NO_PROJECT", "state.json is missing in %q", dir.Name())
		}
		if err != nil {
			return fmt.Errorf("inspect state before write: %w", err)
		}
		if !info.Mode().IsRegular() {
			return problem("E_STATE_INVALID", "state.json in %q is not a regular file", dir.Name())
		}
	} else if err == nil {
		return initStateExists(dir.Name())
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect state before init: %w", err)
	}
	name := ".state-" + rand.Text()
	f, err := createTemporaryState(dir, name)
	if err != nil {
		return fmt.Errorf("create temporary state: %w", err)
	}
	// temporary is the identity of the written file, taken once its data is
	// synced. It stays nil until then: the identity of a new file is not final
	// on every file system (macOS exFAT and FAT32 report a provisional inode
	// number until the first write), so it is never used for a decision that
	// comes before the sync. Before the sync the identity of the created file
	// comes only from the still-open handle, and it is used only by the
	// cleanup: removeTemporaryState compares it with the entry at the
	// temporary name and removes the name only when they still describe the
	// same regular file.
	var temporary os.FileInfo
	committed := false
	// The removal runs before f.Close() deliberately: until the file is
	// synced, temporary is nil and the open handle is the only source of the
	// temporary file's identity, and the cleanup needs that identity for its
	// comparison with the entry at the temporary name.
	defer func() {
		if !committed {
			removeTemporaryState(dir, f, name, temporary)
		}
		f.Close()
	}()
	if err := verifyHeldState(f); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write temporary state: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync temporary state: %w", err)
	}
	temporary, err = temporaryStateIdentity(f)
	if err != nil {
		return fmt.Errorf("inspect temporary state: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary state: %w", err)
	}
	if init != nil && init.beforePublish != nil {
		if err := init.beforePublish(dir); err != nil {
			return err
		}
	}
	if beforeStatePublication != nil {
		if err := beforeStatePublication(dir, name); err != nil {
			return err
		}
	}
	if !sameTemporaryState(dir, name, temporary) {
		return problem("E_STATE_INVALID", "temporary state changed before publication")
	}
	if init != nil {
		committed, err = publishInitState(dir, name, temporary, *init)
		return err
	}
	if err := dir.Rename(name, "state.json"); err != nil {
		return fmt.Errorf("replace state: %w", err)
	}
	return nil
}

// temporaryStateIdentity returns the identity of the temporary state file as
// seen through its open handle. Tests replace it to model a file system that
// reports a provisional identity for a new file.
var temporaryStateIdentity = (*os.File).Stat

// beforeStatePublication runs, when set, after the synced temporary state file
// has been closed and immediately before its identity is confirmed for
// publication. It is nil in production.
var beforeStatePublication func(dir *os.Root, name string) error

// removeTemporaryState removes an unpublished temporary state file, and only
// that file. Once the data is synced, temporary is its final identity. Before
// that no final identity exists, so the identity of the created file is taken
// from the still-open handle instead (f.Stat); when that fails nothing is
// removed. Either way the entry at the temporary name is then compared with
// that identity (sameTemporaryState: dir.Lstat, a regular file, os.SameFile),
// and the name is removed only when they still describe the same file; the
// name alone never decides.
func removeTemporaryState(dir *os.Root, f *os.File, name string, temporary os.FileInfo) {
	if temporary == nil {
		var err error
		if temporary, err = f.Stat(); err != nil {
			return
		}
	}
	if sameTemporaryState(dir, name, temporary) {
		dir.Remove(name)
	}
}

func sameTemporaryState(dir *os.Root, name string, temporary os.FileInfo) bool {
	current, err := dir.Lstat(name)
	return err == nil && current.Mode().IsRegular() && os.SameFile(temporary, current)
}
