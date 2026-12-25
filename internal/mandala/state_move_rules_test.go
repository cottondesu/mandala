package mandala

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestStateFixtureMoveRules(t *testing.T) {
	cases := []struct {
		name                   string
		open                   func(*os.Root, string) (io.Closer, error)
		sharingDeniedOnWindows bool
	}{
		{
			name: "held by Root.OpenRoot",
			open: func(parent *os.Root, path string) (io.Closer, error) {
				return parent.OpenRoot(filepath.Base(path))
			},
		},
		{
			name: "held by os.OpenRoot",
			open: func(_ *os.Root, path string) (io.Closer, error) {
				return os.OpenRoot(path)
			},
			sharingDeniedOnWindows: true,
		},
		{
			name: "held by os.Open",
			open: func(_ *os.Root, path string) (io.Closer, error) {
				return os.Open(path)
			},
			sharingDeniedOnWindows: true,
		},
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
			if runtime.GOOS == "windows" && tc.sharingDeniedOnWindows {
				if !errors.Is(moveErr, windowsSharingViolation) {
					t.Fatalf("rename while holding the directory: %v, want ERROR_SHARING_VIOLATION", moveErr)
				}
				t.Logf("MANDALA_MOVE_PATH=os_refused errno=32 name=ERROR_SHARING_VIOLATION test=%s", t.Name())
			} else {
				if moveErr != nil {
					t.Fatalf("rename while holding the directory: %v", moveErr)
				}
				t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
				if err := os.Rename(to, from); err != nil {
					t.Fatalf("restore source after closing the handle: %v", err)
				}
			}
			if err := os.Rename(from, to); err != nil {
				t.Fatalf("repeat rename after closing the handle: %v", err)
			}
			t.Log("repeat rename after close succeeded")
		})
	}
}
