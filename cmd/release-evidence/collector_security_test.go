package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests cover the post-establishment contract of the collector on every
// platform: every write goes through the pinned evidence directory with
// exclusive creation, the report temporary names follow the collision
// semantics of the design, each write failure surfaces with its handles closed
// exactly once, and a published path that no longer leads to the pinned
// directory is latched.

// trackedSink wraps an evidence sink. It counts the calls of an evidence write
// and can be made to fail at each of them. A reported close error does not keep
// the wrapped file open.
type trackedSink struct {
	evidenceSink
	writeErr, syncErr, closeErr error
	written, synced, closed     int
}

func (s *trackedSink) Write(p []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	n, err := s.evidenceSink.Write(p)
	s.written += n
	return n, err
}

func (s *trackedSink) Sync() error {
	s.synced++
	if s.syncErr != nil {
		return s.syncErr
	}
	return s.evidenceSink.Sync()
}

func (s *trackedSink) Close() error {
	s.closed++
	err := s.evidenceSink.Close()
	if s.closeErr != nil {
		return s.closeErr
	}
	return err
}

// openLog is an openFile seam that behaves like production and records every
// open attempt: its name, whether it was exclusive and through the pinned
// directory, and every sink it handed out.
type openLog struct {
	root         *os.Root
	attempts     []string
	sinks        []*trackedSink
	fail         func(name string) error           // returned instead of opening
	tamper       func(name string, s *trackedSink) // builds a failure into the sink
	nonExclusive int                               // opens without O_EXCL
	foreignRoots int                               // opens through another root than the pinned directory
}

func (l *openLog) open(root *os.Root, name string, flag int) (evidenceSink, error) {
	l.attempts = append(l.attempts, name)
	if flag&os.O_EXCL == 0 {
		l.nonExclusive++
	}
	if root != l.root {
		l.foreignRoots++
	}
	if l.fail != nil {
		if err := l.fail(name); err != nil {
			return nil, err
		}
	}
	f, err := root.OpenFile(name, flag, evidenceFilePerm)
	if err != nil {
		return nil, err
	}
	s := &trackedSink{evidenceSink: f}
	if l.tamper != nil {
		l.tamper(name, s)
	}
	l.sinks = append(l.sinks, s)
	return s, nil
}

// of returns how often name was opened.
func (l *openLog) of(name string) int {
	n := 0
	for _, attempt := range l.attempts {
		if attempt == name {
			n++
		}
	}
	return n
}

// ofPrefix returns every opened name that starts with prefix, in order.
func (l *openLog) ofPrefix(prefix string) []string {
	var names []string
	for _, attempt := range l.attempts {
		if strings.HasPrefix(attempt, prefix) {
			names = append(names, attempt)
		}
	}
	return names
}

func (l *openLog) assertWritesPinnedAndExclusive(t *testing.T) {
	t.Helper()
	if l.nonExclusive != 0 {
		t.Errorf("%d evidence files were opened without O_EXCL, want every open exclusive", l.nonExclusive)
	}
	if l.foreignRoots != 0 {
		t.Errorf("%d evidence files were opened through another root than the pinned evidence directory", l.foreignRoots)
	}
}

func (l *openLog) assertSinksClosedOnce(t *testing.T) {
	t.Helper()
	for i, s := range l.sinks {
		if s.closed != 1 {
			t.Errorf("the evidence file of open attempt %d was closed %d times, want exactly once", i+1, s.closed)
		}
	}
}

// securityCollector returns a Collector over an output directory that
// createOutputDir established, with every open going through log.
func securityCollector(t *testing.T) (c *Collector, out *outputDir, log *openLog, r *scriptedRunner) {
	t.Helper()
	root, _, out := reproOutputDir(t)
	log = &openLog{root: out.child}
	r = &scriptedRunner{script: baseScript()}
	c = reproCollector(out, root, r)
	c.openFile = log.open
	return c, out, log, r
}

// collectWith is reproCollect for a context the test controls.
func collectWith(t *testing.T, c *Collector, ctx context.Context) error {
	t.Helper()
	c.Ctx = ctx
	done := make(chan error, 1)
	go func() { done <- c.Collect() }()
	select {
	case err := <-done:
		return err
	case <-time.After(reproTimeout):
		t.Fatal("Collect did not return within 10 s")
		return nil
	}
}

var (
	manifestTempPattern = regexp.MustCompile(`^manifest\.json\.[0-9a-f]{16}\.tmp$`)
	summaryTempPattern  = regexp.MustCompile(`^summary\.md\.[0-9a-f]{16}\.tmp$`)
	capturePattern      = regexp.MustCompile(`^[0-9]{2}-[a-z0-9-]+\.(stdout|stderr)$`)
)

// evidenceEntryNames returns the names of the entries in dir.
func evidenceEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func temporaryEntries(names []string) []string {
	var tmp []string
	for _, name := range names {
		if strings.HasSuffix(name, ".tmp") {
			tmp = append(tmp, name)
		}
	}
	return tmp
}

func assertNoTemporaryLeft(t *testing.T, out *outputDir) {
	t.Helper()
	if tmp := temporaryEntries(evidenceEntryNames(t, out.path)); len(tmp) != 0 {
		t.Errorf("temporary files left behind: %q", tmp)
	}
}

// assertNoReports asserts that neither report exists: the collection stopped
// before its first report was renamed into place.
func assertNoReports(t *testing.T, out *outputDir) {
	t.Helper()
	for _, name := range []string{"manifest.json", "summary.md"} {
		if _, err := os.Lstat(filepath.Join(out.path, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists after the failed write (%v), want none", name, err)
		}
	}
}

var plantedContent = []byte("planted by someone else\n")

var plantedTime = time.Unix(1700000000, 0).UTC()

// writePlanted creates a file with a fixed modification time, so that a
// truncation or rewrite is visible on any file system.
func writePlanted(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, plantedContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, plantedTime, plantedTime); err != nil {
		t.Fatal(err)
	}
}

// assertPlantedIntact asserts that the file at path is still the planted one:
// same content, same modification time.
func assertPlantedIntact(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Errorf("the entry %s is gone: %v", path, err)
		return
	}
	if !fi.Mode().IsRegular() {
		t.Errorf("the entry %s is no longer a regular file: %v", path, fi.Mode())
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(plantedContent) || !fi.ModTime().Equal(plantedTime) {
		t.Errorf("the entry %s was written: content %q, modification time %s, want %q at %s",
			path, data, fi.ModTime(), plantedContent, plantedTime)
	}
}

// TestOutputExclusiveCreateCollision: captures are created exclusively. An
// entry already present under a capture name, a file or a link, is never
// followed, truncated, removed or retried, and its open failure is reported.
func TestOutputExclusiveCreateCollision(t *testing.T) {
	cases := []struct {
		name  string
		plant func(t *testing.T, out *outputDir) string // returns the directory that must not change
	}{
		{"file", func(t *testing.T, out *outputDir) string {
			writePlanted(t, filepath.Join(out.path, "07-planted.stdout"))
			return out.path
		}},
		{"symlink", func(t *testing.T, out *outputDir) string {
			victimDir := t.TempDir()
			reproSentinelFile(t, victimDir)
			reproSymlink(t, filepath.Join(victimDir, "sentinel"), filepath.Join(out.path, "07-planted.stdout"))
			return victimDir
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, out, log, _ := securityCollector(t)
			guarded := tc.plant(t, out)
			before := reproSnapshot(t, guarded)
			file, sha, size, err := c.writeCapture(&CommandRecord{ID: 7, Slug: "planted"}, ".stdout", []byte("evidence"))
			if !errors.Is(err, fs.ErrExist) {
				t.Fatalf("open failure = %v, want one that reports an existing entry (fs.ErrExist)", err)
			}
			if want := "open " + filepath.Join(out.path, "07-planted.stdout") + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("open failure = %q, want the unchanged diagnostic shape %q<cause>", err.Error(), want)
			}
			if file != "" || sha != "" || size != 0 {
				t.Errorf("a failed capture reports %q, %q, %d, want nothing", file, sha, size)
			}
			if n := log.of("07-planted.stdout"); n != 1 {
				t.Errorf("%d open attempts for a fixed capture name, want exactly one: they are never retried", n)
			}
			reproAssertUntouched(t, guarded, before,
				"release-evidence safety contract (finding A, CWE-59): an entry under a capture name is never followed, truncated or removed")
			log.assertSinksClosedOnce(t)
		})
	}

	t.Run("collection stops at the failed capture", func(t *testing.T) {
		c, out, log, r := securityCollector(t)
		name := "07-initial-head.stdout"
		writePlanted(t, filepath.Join(out.path, name))
		err := reproCollect(t, c)
		if !errors.Is(err, fs.ErrExist) {
			t.Fatalf("Collect error = %v, want one that reports the existing entry (fs.ErrExist)", err)
		}
		if n := log.of(name); n != 1 {
			t.Errorf("%d open attempts for the colliding capture, want exactly one", n)
		}
		if n := log.of("07-initial-head.stderr"); n != 0 {
			t.Errorf("%d open attempts for the stderr capture after the failed stdout capture, want none", n)
		}
		if len(r.calls) != 1 {
			t.Errorf("%d commands were run, want only the one whose capture then failed", len(r.calls))
		}
		assertPlantedIntact(t, filepath.Join(out.path, name))
		log.assertWritesPinnedAndExclusive(t)
		log.assertSinksClosedOnce(t)
	})
}

// TestCollectReportTempCollision: a report is written through a temporary file
// under a random name. Only a collision on such a name is retried, once, with a
// new random name; a second collision is an error; any other open failure keeps
// its first diagnostic; an entry that is already there is left alone.
func TestCollectReportTempCollision(t *testing.T) {
	// plantOnCollide returns an openFile seam that behaves like production
	// except that an entry is already present under the first n temporary
	// names of report, and records their names.
	plantOnCollide := func(n int, report string, collided *[]string) func(root *os.Root, name string, flag int) (evidenceSink, error) {
		return func(root *os.Root, name string, flag int) (evidenceSink, error) {
			if strings.HasPrefix(name, report+".") && len(*collided) < n {
				f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, evidenceFilePerm)
				if err != nil {
					return nil, err
				}
				_, _ = f.Write(plantedContent)
				_ = f.Close()
				_ = os.Chtimes(filepath.Join(root.Name(), name), plantedTime, plantedTime)
				*collided = append(*collided, name)
			}
			return root.OpenFile(name, flag, evidenceFilePerm)
		}
	}

	t.Run("names are random and nothing temporary is left", func(t *testing.T) {
		c, out, log, _ := securityCollector(t)
		if err := reproCollect(t, c); err != nil {
			t.Fatalf("Collect error = %v", err)
		}
		seen := map[string]bool{}
		for _, name := range log.attempts {
			if !capturePattern.MatchString(name) && !manifestTempPattern.MatchString(name) && !summaryTempPattern.MatchString(name) {
				t.Errorf("evidence file %q has neither a capture name nor a random temporary report name", name)
			}
			if strings.HasSuffix(name, ".tmp") {
				if seen[name] {
					t.Errorf("the temporary name %q was used twice", name)
				}
				seen[name] = true
			}
		}
		assertNoTemporaryLeft(t, out)
		reproAssertCompleteEvidence(t, out.path, c.Manifest(), 24)
		if c.Manifest().ReleaseStatus != StatusPASS || out.bindingErr != nil {
			t.Errorf("an ordinary run ended %s with latched error %v, want PASS and no latch", c.Manifest().ReleaseStatus, out.bindingErr)
		}
	})

	t.Run("retried once with a new name", func(t *testing.T) {
		c, out, _, _ := securityCollector(t)
		var collided []string
		c.openFile = plantOnCollide(1, "manifest.json", &collided)
		if err := reproCollect(t, c); err != nil {
			t.Fatalf("Collect error = %v, want nil: a first collision on a temporary name is retried", err)
		}
		if len(collided) != 1 {
			t.Fatalf("%d temporary names collided, want exactly the first one", len(collided))
		}
		assertPlantedIntact(t, filepath.Join(out.path, collided[0]))
		names := evidenceEntryNames(t, out.path)
		if len(names) != 26+1 {
			t.Errorf("%d entries in the evidence directory, want the 26 of a complete run and the colliding entry", len(names))
		}
		if tmp := temporaryEntries(names); len(tmp) != 1 || tmp[0] != collided[0] {
			t.Errorf("temporary entries = %q, want only the colliding one %q", tmp, collided)
		}
		if c.Manifest().ReleaseStatus != StatusPASS {
			t.Errorf("release status = %q, want PASS", c.Manifest().ReleaseStatus)
		}
		if m := readManifest(t, out.path); m.ReleaseStatus != StatusPASS || len(m.BlockedReasons) != 0 {
			t.Errorf("manifest on disk = %s %q, want PASS without reasons", m.ReleaseStatus, m.BlockedReasons)
		}
	})

	t.Run("second collision is an error", func(t *testing.T) {
		c, out, _, r := securityCollector(t)
		var collided []string
		c.openFile = plantOnCollide(2, "manifest.json", &collided)
		err := reproCollect(t, c)
		if !errors.Is(err, fs.ErrExist) {
			t.Fatalf("Collect error = %v, want one that reports the second existing entry (fs.ErrExist)", err)
		}
		if len(collided) != 2 || collided[0] == collided[1] {
			t.Fatalf("temporary names tried = %q, want two different ones", collided)
		}
		for _, name := range collided {
			assertPlantedIntact(t, filepath.Join(out.path, name))
		}
		if names := evidenceEntryNames(t, out.path); len(names) != 2 {
			t.Errorf("entries in the evidence directory = %q, want only the two colliding ones", names)
		}
		if len(r.calls) != 0 {
			t.Errorf("%d commands were run although no report could be written", len(r.calls))
		}
	})

	t.Run("other open failure is not retried", func(t *testing.T) {
		c, out, log, _ := securityCollector(t)
		first := errors.New("first diagnostic")
		second := errors.New("second diagnostic")
		log.fail = func(name string) error {
			if strings.HasPrefix(name, "manifest.json.") {
				if len(log.ofPrefix("manifest.json.")) == 1 {
					return &fs.PathError{Op: "openat", Path: name, Err: first}
				}
				return &fs.PathError{Op: "openat", Path: name, Err: second}
			}
			return nil
		}
		err := reproCollect(t, c)
		if !errors.Is(err, first) || errors.Is(err, second) {
			t.Fatalf("Collect error = %v, want the first diagnostic %v", err, first)
		}
		if n := len(log.ofPrefix("manifest.json.")); n != 1 {
			t.Errorf("%d attempts to open a report temporary file after another open failure, want one", n)
		}
		want := "open " + filepath.Join(out.path, log.attempts[0]) + ": first diagnostic"
		if err == nil || err.Error() != want {
			t.Errorf("Collect error = %q, want %q", err, want)
		}
	})
}

// TestCollectWriteFailures injects a failure into every step of an evidence
// write. Each one surfaces, the temporary file is removed on an ordinary
// failure, the primary error is kept, and the handle is closed exactly once
// with a close error reported.
func TestCollectWriteFailures(t *testing.T) {
	injected := errors.New("injected failure")
	primary := errors.New("primary failure")
	secondary := errors.New("secondary failure")
	// attemptNo reports whether a call is the nth one, counted per closure.
	attemptNo := func(n int) func() bool {
		seen := 0
		return func() bool {
			seen++
			return seen == n
		}
	}
	// failNthReportTemp builds a failure into the nth temporary file of report.
	failNthReportTemp := func(report string, n int, set func(s *trackedSink)) func(*Collector, *openLog) {
		return func(_ *Collector, log *openLog) {
			nth := attemptNo(n)
			log.tamper = func(name string, s *trackedSink) {
				if strings.HasPrefix(name, report+".") && nth() {
					set(s)
				}
			}
		}
	}
	capture := "07-initial-head.stdout"

	cases := []struct {
		name   string
		inject func(c *Collector, log *openLog)
		want   error
		not    error
		check  func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner)
	}{
		{
			name: "capture write",
			inject: func(c *Collector, log *openLog) {
				log.tamper = func(name string, s *trackedSink) {
					if name == capture {
						s.writeErr = injected
					}
				}
			},
			want: injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedAfterFirstCommand(t, out, log, r)
			},
		},
		{
			name: "capture close",
			inject: func(c *Collector, log *openLog) {
				log.tamper = func(name string, s *trackedSink) {
					if name == capture {
						s.closeErr = injected
					}
				}
			},
			want: injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedAfterFirstCommand(t, out, log, r)
			},
		},
		{
			name:   "report write",
			inject: failNthReportTemp("manifest.json", 1, func(s *trackedSink) { s.writeErr = injected }),
			want:   injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedBeforeFirstCommand(t, out, r)
			},
		},
		{
			name:   "report sync",
			inject: failNthReportTemp("manifest.json", 1, func(s *trackedSink) { s.syncErr = injected }),
			want:   injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedBeforeFirstCommand(t, out, r)
				if len(log.sinks) == 0 {
					t.Fatal("no evidence file was opened before the failure")
				}
				if log.sinks[0].synced != 1 {
					t.Errorf("manifest.json was synced %d times before the failure, want once", log.sinks[0].synced)
				}
			},
		},
		{
			name:   "report close",
			inject: failNthReportTemp("manifest.json", 1, func(s *trackedSink) { s.closeErr = injected }),
			want:   injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedBeforeFirstCommand(t, out, r)
			},
		},
		{
			name: "close error after a failed write does not hide the write error",
			inject: failNthReportTemp("manifest.json", 1, func(s *trackedSink) {
				s.writeErr = primary
				s.closeErr = secondary
			}),
			want: primary,
			not:  secondary,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertStoppedBeforeFirstCommand(t, out, r)
			},
		},
		{
			name:   "later report write keeps the earlier reports",
			inject: failNthReportTemp("manifest.json", 3, func(s *trackedSink) { s.writeErr = injected }),
			want:   injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				// The third manifest temporary file is the one written right
				// after the first command: its two captures exist, the manifest
				// on disk is still the one written before that command, and
				// the failed temporary file is removed.
				if len(r.calls) != 1 {
					t.Errorf("%d commands were run, want only the one before the failed report", len(r.calls))
				}
				for _, name := range []string{"07-initial-head.stdout", "07-initial-head.stderr"} {
					if n := log.of(name); n != 1 {
						t.Errorf("%d attempts to write %s, want exactly one", n, name)
					}
				}
				m := readManifest(t, out.path)
				if m.ReleaseStatus != StatusRUNNING || len(m.Queries) != 1 || m.Queries[0].Slug != "initial-head" {
					t.Errorf("manifest.json on disk = %s with %d queries, want the RUNNING one written before the command", m.ReleaseStatus, len(m.Queries))
				}
				assertNoTemporaryLeft(t, out)
			},
		},
		{
			name: "manifest rename",
			inject: func(c *Collector, log *openLog) {
				c.rename = func(root *os.Root, oldName, newName string) error {
					if newName == "manifest.json" {
						return &os.LinkError{Op: "renameat", Old: oldName, New: newName, Err: injected}
					}
					return root.Rename(oldName, newName)
				}
			},
			want: injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertNoCommandRan(t, r)
				assertNoReports(t, out)
				// A failed rename leaves the temporary file in place, as before.
				assertOnlyTemporaryLeft(t, out, log.attempts[0])
			},
		},
		{
			name: "summary rename",
			inject: func(c *Collector, log *openLog) {
				c.rename = func(root *os.Root, oldName, newName string) error {
					if newName == "summary.md" {
						return &os.LinkError{Op: "renameat", Old: oldName, New: newName, Err: injected}
					}
					return root.Rename(oldName, newName)
				}
			},
			want: injected,
			check: func(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
				assertNoCommandRan(t, r)
				// The manifest was renamed into place before the summary's
				// rename failed; the summary exists only as its temporary file.
				if _, err := os.Lstat(filepath.Join(out.path, "manifest.json")); err != nil {
					t.Errorf("manifest.json after the failed summary rename: %v, want the report renamed before it", err)
				}
				if _, err := os.Lstat(filepath.Join(out.path, "summary.md")); err == nil {
					t.Errorf("summary.md exists after its rename failed, want only its temporary file")
				}
				assertOnlyTemporaryLeft(t, out, log.attempts[len(log.attempts)-1])
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, out, log, r := securityCollector(t)
			tc.inject(c, log)
			err := reproCollect(t, c)
			if !errors.Is(err, tc.want) || (tc.not != nil && errors.Is(err, tc.not)) {
				t.Fatalf("Collect error = %v, want one that is %v", err, tc.want)
			}
			log.assertWritesPinnedAndExclusive(t)
			log.assertSinksClosedOnce(t)
			tc.check(t, out, log, r)
			if out.bindingErr != nil {
				t.Errorf("a failed write latched the binding (%v); a write failure says nothing about the path", out.bindingErr)
			}
		})
	}

	t.Run("rename diagnostic keeps its shape", func(t *testing.T) {
		c, out, log, _ := securityCollector(t)
		c.rename = func(root *os.Root, oldName, newName string) error {
			return &os.LinkError{Op: "renameat", Old: oldName, New: newName, Err: injected}
		}
		err := reproCollect(t, c)
		want := fmt.Sprintf("rename %s %s: %v", filepath.Join(out.path, log.attempts[0]), filepath.Join(out.path, "manifest.json"), injected)
		if err == nil || err.Error() != want {
			t.Errorf("Collect error = %v, want %q", err, want)
		}
	})
}

// assertNoCommandRan asserts that the collection returned before it ran any
// command.
func assertNoCommandRan(t *testing.T, r *scriptedRunner) {
	t.Helper()
	if len(r.calls) != 0 {
		t.Errorf("%d commands were run although no report could be written", len(r.calls))
	}
}

// assertOnlyTemporaryLeft asserts that name is the one temporary file left in
// the evidence directory, and a regular one.
func assertOnlyTemporaryLeft(t *testing.T, out *outputDir, name string) {
	t.Helper()
	tmp := temporaryEntries(evidenceEntryNames(t, out.path))
	if len(tmp) != 1 || tmp[0] != name {
		t.Errorf("temporary entries = %q, want only %q", tmp, name)
		return
	}
	if fi, err := os.Lstat(filepath.Join(out.path, name)); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the temporary file of the failed rename: %v, want a regular file left in place", err)
	}
}

// assertStoppedBeforeFirstCommand asserts that the collection returned before
// it ran any command and before any report exists, leaving nothing temporary.
func assertStoppedBeforeFirstCommand(t *testing.T, out *outputDir, r *scriptedRunner) {
	t.Helper()
	assertNoCommandRan(t, r)
	assertNoReports(t, out)
	assertNoTemporaryLeft(t, out)
}

// assertStoppedAfterFirstCommand asserts that the collection returned right
// after its first command: no second command, the report written before that
// command still on disk, nothing temporary.
func assertStoppedAfterFirstCommand(t *testing.T, out *outputDir, log *openLog, r *scriptedRunner) {
	t.Helper()
	if len(r.calls) != 1 {
		t.Errorf("%d commands were run, want only the one whose evidence write then failed", len(r.calls))
	}
	if n := log.of("07-initial-head.stderr"); n != 0 {
		t.Errorf("%d attempts to write the stderr capture after the failed one, want none", n)
	}
	m := readManifest(t, out.path)
	if m.ReleaseStatus != StatusRUNNING || len(m.Queries) != 1 {
		t.Errorf("manifest.json on disk = %s with %d queries, want the RUNNING one written before the command", m.ReleaseStatus, len(m.Queries))
	}
	assertNoTemporaryLeft(t, out)
}

// TestCollectHandlesClosedOnEarlyReturn: when Collect returns early, every
// evidence file it had opened is closed exactly once, and on unix the process
// holds no more descriptors than before.
func TestCollectHandlesClosedOnEarlyReturn(t *testing.T) {
	refused := errors.New("refused")
	cases := []struct {
		name   string
		inject func(c *Collector, log *openLog)
	}{
		{"first report cannot be opened", func(c *Collector, log *openLog) {
			log.fail = func(name string) error {
				if strings.HasPrefix(name, "manifest.json.") {
					return &fs.PathError{Op: "openat", Path: name, Err: refused}
				}
				return nil
			}
		}},
		{"capture cannot be opened", func(c *Collector, log *openLog) {
			log.fail = func(name string) error {
				if name == "07-initial-head.stdout" {
					return &fs.PathError{Op: "openat", Path: name, Err: refused}
				}
				return nil
			}
		}},
		{"capture write fails", func(c *Collector, log *openLog) {
			log.tamper = func(name string, s *trackedSink) {
				if name == "07-initial-head.stdout" {
					s.writeErr = refused
				}
			}
		}},
		{"report sync fails", func(c *Collector, log *openLog) {
			log.tamper = func(name string, s *trackedSink) {
				if strings.HasPrefix(name, "manifest.json.") {
					s.syncErr = refused
				}
			}
		}},
		{"report close fails", func(c *Collector, log *openLog) {
			log.tamper = func(name string, s *trackedSink) {
				if strings.HasPrefix(name, "summary.md.") {
					s.closeErr = refused
				}
			}
		}},
		{"rename fails", func(c *Collector, log *openLog) {
			c.rename = func(root *os.Root, oldName, newName string) error {
				return &os.LinkError{Op: "renameat", Old: oldName, New: newName, Err: refused}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, countable := openDescriptorCount(t)
			c, out, log, _ := securityCollector(t)
			tc.inject(c, log)
			err := reproCollect(t, c)
			if !errors.Is(err, refused) {
				t.Fatalf("Collect error = %v, want the injected failure %v", err, refused)
			}
			log.assertSinksClosedOnce(t)
			if err := out.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			after, _ := openDescriptorCount(t)
			if countable && after != before {
				t.Errorf("%d descriptors open after the failed collection, %d before: a handle leaked", after, before)
			}
		})
	}
}

// TestCollectBindingLostAncestorSwap: once an ancestor of the published path
// was replaced, by a real directory or by nothing, the identity walk observes
// it and the binding is latched. The run goes on writing only into the pinned
// directory.
func TestCollectBindingLostAncestorSwap(t *testing.T) {
	testCollectBindingLostAncestorSwap(t, 0)
}

func TestCollectBindingLostAncestorSwapSimulatedMoveRefusal(t *testing.T) {
	t.Run("access denied", func(t *testing.T) {
		testCollectBindingLostAncestorSwap(t, 5)
	})
	t.Run("sharing violation", func(t *testing.T) {
		testCollectBindingLostAncestorSwap(t, 32)
	})
}

func testCollectBindingLostAncestorSwap(t *testing.T, simulatedErrno syscall.Errno) {
	move := func(from, to string) error {
		return reproMoveFixtureDir(from, to, simulatedErrno)
	}
	cases := []struct {
		name string
		// set returns the swap, the foreign evidence directory before the swap
		// (nil when nothing is swapped in), where it sits afterwards, and
		// where the retained directory ends up.
		set func(t *testing.T, base, parent string) (swap func() error, foreignBefore func() string, foreignAfter func() string, original func() string)
	}{
		{"real directory", func(t *testing.T, base, parent string) (func() error, func() string, func() string, func() string) {
			decoyParent := reproDir(t, base, "decoy-parent")
			decoy := reproDir(t, decoyParent, "evidence")
			reproSentinelFile(t, decoy)
			moved := filepath.Join(base, "parent-moved")
			return func() error {
					if err := move(parent, moved); err != nil {
						return err
					}
					return reproReplaceDir(t, decoyParent, parent)
				}, func() string { return decoy },
				func() string { return filepath.Join(parent, "evidence") }, // where the decoy sits once swapped in
				func() string { return filepath.Join(moved, "evidence") }
		}},
		{"removed", func(t *testing.T, base, parent string) (func() error, func() string, func() string, func() string) {
			moved := filepath.Join(base, "parent-moved")
			return func() error { return move(parent, moved) },
				nil, nil,
				func() string { return filepath.Join(moved, "evidence") }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, parent, out := reproOutputDir(t)
			base := filepath.Dir(parent)
			swap, foreignBefore, foreignAfter, original := tc.set(t, base, parent)
			var before string
			if foreignBefore != nil {
				before = reproSnapshot(t, foreignBefore())
			}
			r, swapped, swapErr := reproSwapRunner(swap)
			c := reproCollector(out, root, r)
			err := reproCollect(t, c)
			refusal := reproCheckSwap(t, *swapped, *swapErr, len(r.calls))
			if simulatedErrno != 0 && (refusal == nil || refusal.errno != simulatedErrno) {
				t.Fatalf("expected simulated move refusal errno %d, got %v", simulatedErrno, *swapErr)
			}
			if refusal != nil {
				if err != nil {
					t.Fatalf("Collect error = %v, want nil after a refused move", err)
				}
				reproAssertCompletedAtOrigin(t, c, out)
				if foreignBefore != nil {
					reproAssertUntouched(t, foreignBefore(), before, reproContractRedirect)
				}
				refusal.requireMoveAfterCollection(t, out)
				return
			}
			if err != nil {
				t.Fatalf("%s: Collect error = %v, want nil (the reports are written into the retained directory)", reproContractBinding, err)
			}
			reproAssertLatched(t, c, out, original())
			reproAssertCompleteEvidence(t, original(), c.Manifest(), 24)
			if foreignAfter == nil {
				if _, err := os.Lstat(out.path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s: the published path exists again (%v); nothing is ever recreated by name", reproContractBinding, err)
				}
				return
			}
			reproAssertUntouched(t, foreignAfter(), before, reproContractRedirect)
		})
	}
}

// TestCollectBindingLostChildSwap: the entry at base is compared with the
// opened child at every verification. A directory, a link or nothing in its
// place is observed and latched, and the latch stays set.
func TestCollectBindingLostChildSwap(t *testing.T) {
	cases := []struct {
		name string
		// plant puts something else, or nothing, at the published path and
		// returns the directory that must not change, or "".
		plant func(t *testing.T, base, published string) string
	}{
		{"real directory", func(t *testing.T, base, published string) string {
			if err := reproReplaceDir(t, reproDir(t, base, "decoy"), published); err != nil {
				t.Fatal(err)
			}
			reproSentinelFile(t, published)
			return published
		}},
		{"symlink", func(t *testing.T, base, published string) string {
			decoy := reproDir(t, base, "decoy")
			reproSentinelFile(t, decoy)
			reproSymlink(t, decoy, published)
			return decoy
		}},
		{"removed", func(t *testing.T, base, published string) string { return "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, parent, out := reproOutputDir(t)
			base := filepath.Dir(parent)
			out.verify()
			if out.bindingErr != nil {
				t.Fatalf("an unchanged path latched the binding: %v", out.bindingErr)
			}
			if err := reproMoveDir(t, out.path, filepath.Join(base, "evidence-moved")); err != nil {
				var refusal *reproMoveRefusal
				if errors.As(err, &refusal) {
					out.verify()
					if out.bindingErr != nil {
						t.Fatalf("the published path was never replaced, yet the binding latched: %v", out.bindingErr)
					}
					refusal.requireMoveAfterCollection(t, out)
					return
				}
				t.Fatal(err)
			}
			t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
			guarded := tc.plant(t, base, out.path)
			var guardedBefore string
			if guarded != "" {
				guardedBefore = reproSnapshot(t, guarded)
			}
			out.verify()
			want := reproLatchReason(out.path)
			if out.bindingErr == nil || out.bindingErr.Error() != want {
				t.Fatalf("%s: latched error = %v, want %q", reproContractBinding, out.bindingErr, want)
			}
			// Latched once, never cleared.
			out.verify()
			if out.bindingErr == nil || out.bindingErr.Error() != want {
				t.Fatalf("%s: a second verification changed the latch to %v", reproContractBinding, out.bindingErr)
			}
			if guarded != "" {
				reproAssertUntouched(t, guarded, guardedBefore,
					"release-evidence safety contract (finding A, CWE-59): verifying the binding writes nothing")
			}
		})
	}
}

// TestCollectBindingFailureIsLatched: once the binding is latched it is never
// cleared. A run that passes every gate ends BLOCKED with exactly one reason
// even when the published path leads to the pinned directory again, and an
// interrupt keeps its flag next to the reason.
func TestCollectBindingFailureIsLatched(t *testing.T) {
	t.Run("control without a swap", func(t *testing.T) {
		root, _, out := reproOutputDir(t)
		r, swapped, _ := reproSwapRunner(func() error { return nil })
		c := reproCollector(out, root, r)
		if err := reproCollect(t, c); err != nil {
			t.Fatalf("Collect error = %v", err)
		}
		if !*swapped || c.Manifest().ReleaseStatus != StatusPASS || out.bindingErr != nil {
			t.Errorf("control: swapped = %v, release status = %q, latched = %v; want PASS without a latch", *swapped, c.Manifest().ReleaseStatus, out.bindingErr)
		}
	})

	t.Run("restored before the end", func(t *testing.T) {
		root, parent, out := reproOutputDir(t)
		base := filepath.Dir(parent)
		decoy := reproDir(t, base, "decoy")
		reproSentinelFile(t, decoy)
		before := reproSnapshot(t, decoy)
		moved := filepath.Join(base, "evidence-moved")
		var swapped bool
		var hookErr error
		r := &scriptedRunner{script: baseScript()}
		r.hook = func(callNo int, key string, c *Collector) {
			switch callNo {
			case 1:
				hookErr = reproMoveDir(t, out.path, moved)
				if hookErr != nil {
					return
				}
				hookErr = reproReplaceDir(t, decoy, out.path)
				swapped = hookErr == nil
			case 2:
				hookErr = reproReplaceDir(t, out.path, decoy)
				if hookErr != nil {
					return
				}
				hookErr = reproReplaceDir(t, moved, out.path)
			}
		}
		c := reproCollector(out, root, r)
		err := reproCollect(t, c)
		var refusal *reproMoveRefusal
		if !swapped && errors.As(hookErr, &refusal) {
			if err != nil {
				t.Fatalf("Collect error = %v", err)
			}
			reproAssertCompletedAtOrigin(t, c, out)
			reproAssertUntouched(t, decoy, before, reproContractRedirect)
			refusal.requireMoveAfterCollection(t, out)
			return
		}
		if !swapped {
			t.Fatalf("the output directory entry was never replaced: %v", hookErr)
		}
		if err != nil {
			t.Fatalf("%s: Collect error = %v, want nil", reproContractBinding, err)
		}
		if hookErr != nil {
			t.Fatalf("restoring the published path: %v", hookErr)
		}
		t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
		// The published path leads to the pinned directory again ...
		entry, err := os.Lstat(out.path)
		if err != nil || !os.SameFile(entry, out.childID) {
			t.Fatalf("the published path does not lead to the retained directory again: %v", err)
		}
		// ... and the run is still BLOCKED, with the one reason.
		reproAssertLatched(t, c, out, out.path)
		reproAssertCompleteEvidence(t, out.path, c.Manifest(), 24)
		reproAssertUntouched(t, decoy, before, reproContractRedirect)
		// Another persist keeps it that way.
		if err := c.persist(); err != nil {
			t.Fatalf("persist: %v", err)
		}
		reproAssertLatched(t, c, out, out.path)
	})

	t.Run("interrupt flag is kept", func(t *testing.T) {
		root, parent, out := reproOutputDir(t)
		base := filepath.Dir(parent)
		moved := filepath.Join(base, "evidence-moved")
		var swapped bool
		var hookErr error
		ctx, cancel := context.WithTimeout(context.Background(), reproTimeout)
		defer cancel()
		r := &scriptedRunner{script: baseScript()}
		r.hook = func(callNo int, key string, c *Collector) {
			switch callNo {
			case 1:
				hookErr = reproMoveDir(t, out.path, moved)
				swapped = hookErr == nil
			case 2:
				cancel()
			}
		}
		c := reproCollector(out, root, r)
		err := collectWith(t, c, ctx)
		var refusal *reproMoveRefusal
		if !swapped && errors.As(hookErr, &refusal) {
			if err != nil {
				t.Fatalf("Collect error = %v", err)
			}
			m := c.Manifest()
			if !m.Interrupted || m.ReleaseStatus != StatusBLOCKED || out.bindingErr != nil {
				t.Errorf("interrupted collection at the original path: interrupted=%v, status=%q, binding error=%v", m.Interrupted, m.ReleaseStatus, out.bindingErr)
			}
			if onDisk := readManifest(t, out.path); !onDisk.Interrupted {
				t.Error("interrupted collection at the original path did not persist the interrupt")
			}
			refusal.requireMoveAfterCollection(t, out)
			return
		}
		if !swapped {
			t.Fatalf("the output directory entry was never replaced: %v", hookErr)
		}
		if err != nil {
			t.Fatalf("%s: Collect error = %v, want nil", reproContractBinding, err)
		}
		t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
		m := c.Manifest()
		if !m.Interrupted {
			t.Errorf("the interrupt flag was cleared by the latched binding")
		}
		if m.ReleaseStatus != StatusBLOCKED {
			t.Errorf("release status = %q, want BLOCKED", m.ReleaseStatus)
		}
		latch := 0
		interrupted := false
		for _, reason := range m.BlockedReasons {
			if reason == reproLatchReason(out.path) {
				latch++
			}
			if strings.Contains(reason, "collection was interrupted") {
				interrupted = true
			}
		}
		if latch != 1 || !interrupted {
			t.Errorf("blocked reasons = %q, want the interrupt reason and exactly one for the lost binding", m.BlockedReasons)
		}
		if onDisk := readManifest(t, moved); !onDisk.Interrupted || len(onDisk.BlockedReasons) == 0 {
			t.Errorf("manifest.json in the retained directory = interrupted %v with reasons %q", onDisk.Interrupted, onDisk.BlockedReasons)
		}
	})
}
