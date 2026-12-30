package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The separate output-directory setup fixtures only recognize errno 32.
var errReproSharingDenied = errors.New("the platform refused to rename a directory this code holds a handle on")

type reproMoveRefusal struct {
	from, to string
	identity os.FileInfo
	cause    error
	errno    syscall.Errno
	name     string
}

func (r *reproMoveRefusal) Error() string { return r.cause.Error() }
func (r *reproMoveRefusal) Unwrap() error { return r.cause }
func (r *reproMoveRefusal) Is(target error) bool {
	return target == errReproSharingDenied && r.errno == 32
}

func reproDirectoryIdentity(path string) (os.FileInfo, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, statErr := dir.Stat()
	return info, errors.Join(statErr, dir.Close())
}

func (r *reproMoveRefusal) checkUnmoved() error {
	if _, err := os.Lstat(r.to); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destination %s must be absent: stat error %v", r.to, err)
	}
	info, err := reproDirectoryIdentity(r.from)
	if err != nil {
		return err
	}
	if !os.SameFile(r.identity, info) {
		return fmt.Errorf("source %s changed directory identity", r.from)
	}
	return nil
}

// reproMoveDir reports only a proved refusal as a reproMoveRefusal. Hooks may
// run on the collection goroutine, so they return fixture errors.
func reproMoveDir(t *testing.T, from, to string) error {
	t.Helper()
	return reproMoveFixtureDir(from, to, 0)
}

func reproMoveFixtureDir(from, to string, simulatedErrno syscall.Errno) error {
	identity, err := reproDirectoryIdentity(from)
	if err != nil {
		return fmt.Errorf("identify move source %s: %w", from, err)
	}
	var errno syscall.Errno
	var name string
	if simulatedErrno != 0 {
		err = &os.LinkError{Op: "rename", Old: from, New: to, Err: simulatedErrno}
		errno, name = simulatedErrno, reproMoveErrnoName(simulatedErrno)
	} else {
		err = os.Rename(from, to)
		errno, name = nativeReproMoveErrno(err)
	}
	if name == "" {
		return err
	}
	refusal := &reproMoveRefusal{from: from, to: to, identity: identity, cause: err, errno: errno, name: name}
	if proofErr := refusal.checkUnmoved(); proofErr != nil {
		return fmt.Errorf("%w; cannot verify that the move was refused: %v", err, proofErr)
	}
	return refusal
}

func reproMoveErrnoName(errno syscall.Errno) string {
	switch errno {
	case 5:
		return "ERROR_ACCESS_DENIED"
	case 32:
		return "ERROR_SHARING_VIOLATION"
	default:
		return ""
	}
}

func reproReplaceDir(t *testing.T, from, to string) error {
	t.Helper()
	err := reproMoveDir(t, from, to)
	var refusal *reproMoveRefusal
	if errors.As(err, &refusal) {
		return fmt.Errorf("install replacement after moving original: %w", refusal.cause)
	}
	return err
}

func (r *reproMoveRefusal) requireMoveAfterCollection(t *testing.T, out *outputDir) {
	t.Helper()
	t.Logf("MANDALA_MOVE_PATH=os_refused errno=%d name=%s test=%s", r.errno, r.name, t.Name())
	if err := r.checkUnmoved(); err != nil {
		t.Fatalf("verify refused move after collection: %v (original error: %v)", err, r.cause)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close output before move control: %v", err)
	}
	reproUnheldMoveControl(t, filepath.Dir(r.from))
	const tries = 50
	for attempt := 1; ; attempt++ {
		err := os.Rename(r.from, r.to)
		if err == nil {
			t.Logf("post-collection move control succeeded after %d attempt(s)", attempt)
			return
		}
		if _, name := nativeReproMoveErrno(err); attempt == tries || name == "" {
			t.Fatalf("post-collection move control failed after %d attempt(s): %v", attempt, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func reproUnheldMoveControl(t *testing.T, base string) {
	t.Helper()
	from, err := os.MkdirTemp(base, "control-unheld-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, from+"-moved"); err != nil {
		t.Fatalf("unheld move control: %v", err)
	}
}
