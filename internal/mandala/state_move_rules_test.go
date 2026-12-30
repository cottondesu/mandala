package mandala

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestStateFixtureMoveRules records how the platform answers the rename of a
// directory that is held open through each kind of handle the tests use. The
// outcome is observed and logged, not assumed: a platform that refuses the
// rename answers with ERROR_ACCESS_DENIED or ERROR_SHARING_VIOLATION on
// Windows, and either answer is a classified refusal for the fixture seam.
// Whatever the platform answered, the same rename has to succeed once the
// handle is closed.
func TestStateFixtureMoveRules(t *testing.T) {
	cases := []struct {
		name string
		open func(*os.Root, string) (io.Closer, error)
	}{
		{name: "held by Root.OpenRoot", open: func(parent *os.Root, path string) (io.Closer, error) {
			return parent.OpenRoot(filepath.Base(path))
		}},
		{name: "held by os.OpenRoot", open: func(_ *os.Root, path string) (io.Closer, error) {
			return os.OpenRoot(path)
		}},
		{name: "held by os.Open", open: func(_ *os.Root, path string) (io.Closer, error) {
			return os.Open(path)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			from := filepath.Join(base, "held")
			to := from + "-moved"
			if err := os.Mkdir(from, 0700); err != nil {
				t.Fatal(err)
			}
			// On Windows the nested Root.OpenRoot uses FILE_SHARE_DELETE.
			// The path-based os.OpenRoot and os.Open do not.
			parent, err := os.OpenRoot(base)
			if err != nil {
				t.Fatal(err)
			}
			defer parent.Close()
			handle, err := tc.open(parent, from)
			if err != nil {
				t.Fatal(err)
			}
			moveErr := os.Rename(from, to)
			if err := handle.Close(); err != nil {
				t.Fatalf("close held directory: %v", err)
			}
			switch {
			case moveErr == nil:
				t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
				if err := os.Rename(to, from); err != nil {
					t.Fatalf("restore source after closing the handle: %v", err)
				}
			default:
				// Windows refuses the move of a directory held through a
				// path-based handle with ERROR_SHARING_VIOLATION or
				// ERROR_ACCESS_DENIED. Which one the platform answers is
				// recorded, not assumed.
				var errno syscall.Errno
				if !errors.As(moveErr, &errno) || stateMoveRefusalName(errno) == "" {
					t.Fatalf("rename while holding the directory: %v, want a move or a known platform refusal", moveErr)
				}
				t.Logf("MANDALA_MOVE_PATH=os_refused errno=%d name=%s test=%s", errno, stateMoveRefusalName(errno), t.Name())
			}
			if err := os.Rename(from, to); err != nil {
				t.Fatalf("repeat rename after closing the handle: %v", err)
			}
			t.Log("repeat rename after close succeeded")
		})
	}
}
