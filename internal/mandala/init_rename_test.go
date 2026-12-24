//go:build windows || (linux && (amd64 || arm64)) || (darwin && cgo && mandala_darwin_exclusive_rename)

package mandala

import (
	"errors"
	"os"
	"testing"
)

func TestInitNativeRenameDoesNotReplaceState(t *testing.T) {
	testInitDoesNotReplaceStateAppearingBeforePublication(t, nativeRenameHooks(t))
}

func TestInitNativeRenamePublishesCompleteState(t *testing.T) {
	root := t.TempDir()
	state := newInitState(t)
	if err := initProject(root, state, nativeRenameHooks(t)); err != nil {
		t.Fatal(err)
	}
	requireOnlyStateFile(t, root)
	loaded, err := Load(root)
	if err != nil || loaded.Goal != state.Goal {
		t.Fatalf("native init: goal = %q, err = %v", loaded.Goal, err)
	}
}

func nativeRenameHooks(t *testing.T) initHooks {
	t.Helper()
	return initHooks{
		link: func(*os.Root, string, string) error {
			if preferInitRename {
				t.Fatal("native rename unexpectedly fell back to link")
			}
			return errors.ErrUnsupported
		},
	}
}
