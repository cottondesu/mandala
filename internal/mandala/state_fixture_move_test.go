package mandala

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

const windowsMoveAccessDenied = syscall.Errno(5)

type stateMoveRefusal struct {
	from, to string
	identity os.FileInfo
	err      error
	errno    syscall.Errno
	name     string
}

func stateMoveRefusalName(errno syscall.Errno) string {
	switch errno {
	case windowsMoveAccessDenied:
		return "ERROR_ACCESS_DENIED"
	case windowsSharingViolation:
		return "ERROR_SHARING_VIOLATION"
	default:
		return ""
	}
}

func (r *stateMoveRefusal) checkUnmoved() error {
	if _, err := os.Lstat(r.to); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destination %s must be absent: stat error %v", r.to, err)
	}
	info, err := readDirectoryIdentity(r.from)
	if err != nil {
		return err
	}
	if !os.SameFile(r.identity, info) {
		return fmt.Errorf("source %s changed directory identity", r.from)
	}
	return nil
}

func moveStateFixtureDir(from, to string, simulatedErrno syscall.Errno) (*stateMoveRefusal, error) {
	identity, err := readDirectoryIdentity(from)
	if err != nil {
		return nil, fmt.Errorf("identify move source %s: %w", from, err)
	}
	if simulatedErrno != 0 {
		err = &os.LinkError{Op: "rename", Old: from, New: to, Err: simulatedErrno}
	} else {
		err = os.Rename(from, to)
	}
	if err == nil {
		return nil, nil
	}
	var errno syscall.Errno
	if (runtime.GOOS != "windows" && simulatedErrno == 0) || !errors.As(err, &errno) {
		return nil, err
	}
	name := stateMoveRefusalName(errno)
	if name == "" {
		return nil, err
	}
	refusal := &stateMoveRefusal{from: from, to: to, identity: identity, err: err, errno: errno, name: name}
	if proofErr := refusal.checkUnmoved(); proofErr != nil {
		return nil, fmt.Errorf("%w; cannot verify that the move was refused: %v", err, proofErr)
	}
	return refusal, nil
}

type stateFixtureSwap struct {
	refusal        *stateMoveRefusal
	simulatedErrno syscall.Errno
	// sourceRemovedByCommand is set when the command under test removes the
	// moved directory itself before the swap. The original cannot be
	// identified again and the refused rename cannot be repeated against it; a
	// fresh directory at its path is moved instead. clean no longer removes
	// the .mandala boundary, so its tests leave this unset.
	sourceRemovedByCommand bool
}

func (s *stateFixtureSwap) move(from, to string) (bool, error) {
	refusal, err := moveStateFixtureDir(from, to, s.simulatedErrno)
	s.refusal = refusal
	return refusal == nil && err == nil, err
}

func (s *stateFixtureSwap) replace(from, to string) error {
	refusal, err := moveStateFixtureDir(from, to, 0)
	if refusal != nil {
		return fmt.Errorf("install replacement after moving original: %w", refusal.err)
	}
	return err
}

func (s *stateFixtureSwap) requireSwapSucceeded(t *testing.T, contract string, err error, verifyRefusal func()) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: rebind fixture failed: %v", contract, err)
	}
	if s.refusal == nil {
		if s.simulatedErrno != 0 {
			t.Fatalf("%s: simulated move refusal did not occur", contract)
		}
		t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
		return
	}
	r := s.refusal
	t.Logf("MANDALA_MOVE_PATH=os_refused errno=%d name=%s test=%s", r.errno, r.name, t.Name())
	verifyRefusal()
	if s.sourceRemovedByCommand {
		// The command removed the refused source itself: nothing of it can
		// have moved, both paths must be absent, and a fresh directory at the
		// same path must move once the command has returned.
		requireAbsent(t, contract, r.from)
		requireAbsent(t, contract, r.to)
		if err := os.Mkdir(r.from, 0700); err != nil {
			t.Fatalf("%s: recreate the removed source for the move control: %v", contract, err)
		}
		r.requireMoveAfterCommand(t, contract)
		return
	}
	if proofErr := r.checkUnmoved(); proofErr != nil {
		t.Errorf("%s: verify refused move after the command: %v (original error: %v)", contract, proofErr, r.err)
	}
	control, err := os.MkdirTemp(filepath.Dir(r.from), "unheld-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(control, control+"-moved"); err != nil {
		t.Fatalf("%s: unheld move control: %v", contract, err)
	}
	r.requireMoveAfterCommand(t, contract)
}

func (r *stateMoveRefusal) requireMoveAfterCommand(t *testing.T, contract string) {
	t.Helper()
	const tries = 50
	for attempt := 1; ; attempt++ {
		err := os.Rename(r.from, r.to)
		if err == nil {
			t.Logf("%s: post-command move control succeeded after %d attempt(s)", contract, attempt)
			return
		}
		var errno syscall.Errno
		if attempt == tries || !errors.As(err, &errno) || stateMoveRefusalName(errno) == "" {
			t.Fatalf("%s: post-command move control failed after %d attempt(s): %v", contract, attempt, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
