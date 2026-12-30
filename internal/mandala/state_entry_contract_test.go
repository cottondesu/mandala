package mandala

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Finding csf_e9674c91be0e1bf01d5c6ff9 (CWE-367) contracts: every state.json
// entry that is not a small, valid, regular file must be refused with today's
// problem code and message, at the Load level and through the CLI, without
// hanging and without writing anything.

const stateEntryValid = `{"schema_version":1,"goal":"goal","cells":[]}`

type stateEntryCase struct {
	name string
	code string
	// message is the exact message when it does not embed a directory name.
	message string
	// prefix and suffix pin messages that embed the .mandala directory name.
	prefix, suffix string
	// cliMessage is set when the CLI stops before it reaches Load and so
	// reports a message of its own.
	cliMessage string
	// prepare (re)creates the state entry. It must be repeatable.
	prepare func(t *testing.T, root, statePath string)
	// hook, when set, runs at the state.json open through the openStateFile
	// seam, after the lstat type check.
	hook func(t *testing.T, statePath string) error
}

func TestB4StateEntryContracts(t *testing.T) {
	writeEntry := func(content []byte) func(*testing.T, string, string) {
		return func(t *testing.T, _, statePath string) {
			t.Helper()
			removeStateEntry(t, statePath)
			if err := os.WriteFile(statePath, content, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	oversized := bytes.Repeat([]byte("x"), maxStateBytes+1)

	cases := []stateEntryCase{
		{
			name: "directory", code: "E_STATE_INVALID",
			prefix: `state.json in "`, suffix: `.mandala" is not a regular file`,
			prepare: func(t *testing.T, _, statePath string) {
				t.Helper()
				removeStateEntry(t, statePath)
				if err := os.Mkdir(statePath, 0700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink", code: "E_STATE_INVALID",
			prefix: `state.json in "`, suffix: `.mandala" is not a regular file`,
			prepare: func(t *testing.T, _, statePath string) {
				t.Helper()
				target := statePath + ".target"
				removeStateEntry(t, statePath)
				removeStateEntry(t, target)
				if err := os.WriteFile(target, []byte(stateEntryValid), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, statePath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			},
		},
		{
			name: "socket", code: "E_STATE_INVALID",
			prefix: `state.json in "`, suffix: `.mandala" is not a regular file`,
			prepare: func(t *testing.T, _, statePath string) {
				t.Helper()
				removeStateEntry(t, statePath)
				// The socket is bound at a short path (sun_path is limited)
				// and renamed into place.
				socketPath := filepath.Join(t.TempDir(), "s")
				listener, err := net.Listen("unix", socketPath)
				if err != nil {
					t.Skipf("unix socket unavailable: %v", err)
				}
				t.Cleanup(func() { listener.Close() })
				if err := os.Rename(socketPath, statePath); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "oversized", code: "E_STATE_INVALID", message: "state exceeds 1 MiB",
			prepare: writeEntry(oversized),
		},
		{
			name: "grows-in-place-after-lstat", code: "E_STATE_INVALID", message: "state is oversized or not UTF-8",
			prepare: writeEntry([]byte(stateEntryValid)),
			hook: func(t *testing.T, statePath string) error {
				t.Helper()
				f, err := os.OpenFile(statePath, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					return err
				}
				defer f.Close()
				_, err = f.Write(oversized)
				return err
			},
		},
		{
			name: "replaced-with-oversized-after-lstat", code: "E_STATE_INVALID", message: "state.json changed while opening",
			prepare: writeEntry([]byte(stateEntryValid)),
			hook: func(t *testing.T, statePath string) error {
				t.Helper()
				if err := os.Rename(statePath, statePath+".orig"); err != nil {
					return err
				}
				return os.WriteFile(statePath, oversized, 0600)
			},
		},
		{
			name: "invalid-utf8", code: "E_STATE_INVALID", message: "state is oversized or not UTF-8",
			prepare: writeEntry([]byte("{\"schema_version\":1,\"goal\":\"\xff\",\"cells\":[]}")),
		},
		{
			name: "invalid-json", code: "E_STATE_INVALID", prefix: "invalid JSON:",
			prepare: writeEntry([]byte(`{"schema_version":1,"goal":"goal","cells":[}`)),
		},
		{
			name: "trailing-json", code: "E_STATE_INVALID", message: "state contains trailing JSON",
			prepare: writeEntry([]byte(stateEntryValid + " {}")),
		},
		{
			name: "duplicate-keys", code: "E_STATE_INVALID", message: `invalid JSON: duplicate JSON field "goal"`,
			prepare: writeEntry([]byte(`{"schema_version":1,"goal":"goal","cells":[],"goal":"other"}`)),
		},
		{
			name: "unknown-field", code: "E_STATE_INVALID", message: `invalid JSON: json: unknown field "extra"`,
			prepare: writeEntry([]byte(`{"schema_version":1,"goal":"goal","cells":[],"extra":1}`)),
		},
		{
			name: "missing-required-field", code: "E_STATE_INVALID", message: "state is missing a required field",
			prepare: writeEntry([]byte(`{"schema_version":1,"goal":"goal"}`)),
		},
		{
			name: "cell-missing-field", code: "E_STATE_INVALID", message: "cell 0 is missing a required field",
			prepare: writeEntry([]byte(`{"schema_version":1,"goal":"goal","cells":[{"id":"a","parent":"","status":"open"}]}`)),
		},
		{
			name: "missing-state", code: "E_NO_PROJECT",
			prefix: `state.json is missing in "`, suffix: `.mandala"`,
			prepare: func(t *testing.T, _, statePath string) {
				t.Helper()
				removeStateEntry(t, statePath)
			},
		},
		{
			name: "missing-mandala", code: "E_NO_PROJECT",
			prefix: `project directory "`, suffix: `" is missing`,
			cliMessage: "no .mandala project found",
			prepare: func(t *testing.T, _, statePath string) {
				t.Helper()
				if err := os.RemoveAll(filepath.Dir(statePath)); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testStateEntryContract(t, tc)
		})
	}
}

func testStateEntryContract(t *testing.T, tc stateEntryCase) {
	const contract = "state entry contract"
	root := initBatchProject(t, "state entry")
	statePath := batchStatePath(root)
	// The CLI resolves the project to a canonical path (project.go:56) before
	// it calls Load. Load is exercised on that same path, so that the two
	// report the same message for messages that embed the directory name.
	loadRoot, err := canonicalDirectory(root)
	if err != nil {
		t.Fatalf("%s: %s: resolve project: %v", contract, tc.name, err)
	}
	if tc.hook != nil {
		withStateOpenHook(t, func(*os.Root) error { return tc.hook(t, statePath) })
	}

	var loadMessage string
	for _, entry := range []string{"load", "status", "add"} {
		tc.prepare(t, root, statePath)
		before := fingerprintStateDir(t, filepath.Dir(statePath))
		var code, message string
		switch entry {
		case "load":
			_, err := loadStateReproBounded(t, contract+": "+tc.name, loadRoot)
			if err == nil {
				t.Fatalf("%s: %s: Load accepted the entry as valid state", contract, tc.name)
			}
			var p *Problem
			if !errors.As(err, &p) {
				t.Fatalf("%s: %s: Load returned a non-problem error: %v", contract, tc.name, err)
			}
			code, message = p.Code, p.Message
			loadMessage = message
			requireStateEntryMessage(t, contract+": "+tc.name+" (load)", tc, message)
		default:
			args := []string{"add", "beta"}
			if entry == "status" {
				args = []string{"status"}
			}
			exit, out, diagnostics := runStateReproBounded(t, contract+": "+tc.name, func() (int, string, string) {
				return runTestCommand(root, args...)
			})
			if exit != 2 || out != "" || !strings.HasPrefix(diagnostics, "mandala: ") || !strings.HasSuffix(diagnostics, "\n") {
				t.Fatalf("%s: %s: `mandala %s` exit=%d stdout=%q stderr=%q, want exit 2, empty stdout, and one mandala diagnostic", contract, tc.name, strings.Join(args, " "), exit, out, diagnostics)
			}
			line := strings.TrimSuffix(strings.TrimPrefix(diagnostics, "mandala: "), "\n")
			separator := strings.Index(line, ": ")
			if separator < 0 {
				t.Fatalf("%s: %s: `mandala %s` diagnostic %q is not \"<code>: <message>\"", contract, tc.name, strings.Join(args, " "), line)
			}
			code, message = line[:separator], line[separator+2:]
			if tc.cliMessage == "" {
				// The CLI reaches Load, so it must report the very same
				// code and message.
				if message != loadMessage {
					t.Errorf("%s: %s: `mandala %s` reported %q, want the Load message %q", contract, tc.name, strings.Join(args, " "), message, loadMessage)
				}
				requireStateEntryMessage(t, contract+": "+tc.name+" ("+entry+")", tc, message)
			} else if message != tc.cliMessage {
				t.Errorf("%s: %s: `mandala %s` reported %q, want %q", contract, tc.name, strings.Join(args, " "), message, tc.cliMessage)
			}
		}
		if code != tc.code {
			t.Errorf("%s: %s: %s reported code %s, want %s", contract, tc.name, entry, code, tc.code)
		}
		if tc.hook == nil {
			if after := fingerprintStateDir(t, filepath.Dir(statePath)); !after.sameAs(before) {
				t.Errorf("%s: %s: %s changed the state directory\nbefore=%v\nafter=%v", contract, tc.name, entry, before, after)
			}
		}
	}
}

func requireStateEntryMessage(t *testing.T, contract string, tc stateEntryCase, message string) {
	t.Helper()
	if tc.message != "" && message != tc.message {
		t.Errorf("%s: message %q, want %q", contract, message, tc.message)
	}
	if tc.prefix != "" && !strings.HasPrefix(message, tc.prefix) {
		t.Errorf("%s: message %q, want prefix %q", contract, message, tc.prefix)
	}
	if tc.suffix != "" && !strings.HasSuffix(message, tc.suffix) {
		t.Errorf("%s: message %q, want suffix %q", contract, message, tc.suffix)
	}
}

// removeStateEntry removes a file, symlink, socket, or empty directory.
func removeStateEntry(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// stateDirFingerprint is what a refused command must leave behind: the same
// entries, the same state.json type, bytes, and mtime. data and mtime are
// zero for a missing or non-regular entry.
type stateDirFingerprint struct {
	names []string
	mode  fs.FileMode
	data  []byte
	mtime time.Time
}

func (f stateDirFingerprint) String() string {
	return fmt.Sprintf("entries=%v state.json mode=%v mtime=%v bytes=%q", f.names, f.mode, f.mtime, f.data)
}

// sameAs reports whether both fingerprints describe the same directory state.
func (f stateDirFingerprint) sameAs(other stateDirFingerprint) bool {
	return slices.Equal(f.names, other.names) && f.mode == other.mode &&
		f.mtime.Equal(other.mtime) && bytes.Equal(f.data, other.data)
}

func fingerprintStateDir(t *testing.T, dir string) stateDirFingerprint {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read %s: %v", dir, err)
	}
	fingerprint := stateDirFingerprint{}
	for _, entry := range entries {
		fingerprint.names = append(fingerprint.names, entry.Name())
	}
	slices.Sort(fingerprint.names)
	statePath := filepath.Join(dir, "state.json")
	info, err := os.Lstat(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return fingerprint
	}
	if err != nil {
		t.Fatalf("stat %s: %v", statePath, err)
	}
	fingerprint.mode = info.Mode()
	if !info.Mode().IsRegular() {
		return fingerprint
	}
	fingerprint.mtime = info.ModTime()
	if fingerprint.data, err = os.ReadFile(statePath); err != nil {
		t.Fatalf("read %s: %v", statePath, err)
	}
	return fingerprint
}
