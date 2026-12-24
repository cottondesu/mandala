package mandala

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

// selectInitPublicationOrder places the native no-replace rename ahead of the
// hard link, or behind it, for one test and restores the platform order
// afterwards.
func selectInitPublicationOrder(t *testing.T, renameFirst bool) {
	t.Helper()
	previous := initPublicationPrefersRename
	initPublicationPrefersRename = renameFirst
	t.Cleanup(func() { initPublicationPrefersRename = previous })
}

// TestInitRenameFailureClassification pins which renameat2 results prove that
// the no-replace method is unavailable. Only those match errors.ErrUnsupported;
// a collision, a permission refusal, a read-only file system and an I/O error
// are reported as returned.
func TestInitRenameFailureClassification(t *testing.T) {
	const linuxEIO, linuxEACCES, linuxEEXIST, linuxEROFS, linuxELOOP = 5, 13, 17, 30, 40
	for _, errno := range []syscall.Errno{linuxEPERM, linuxEINVAL, linuxENOSYS, linuxEOPNOTSUPP} {
		err := initRenameFailure(errno)
		if !errors.Is(err, errors.ErrUnsupported) || !errors.Is(err, errno) {
			t.Fatalf("renameat2 errno %d = %v, want an unsupported result that keeps the errno", errno, err)
		}
		want := fmt.Sprintf("renameat2: %v (unsupported operation)", errno)
		if err.Error() != want {
			t.Fatalf("renameat2 errno %d = %q, want %q", errno, err, want)
		}
	}
	for _, errno := range []syscall.Errno{linuxEEXIST, linuxEACCES, linuxEROFS, linuxEIO, linuxELOOP} {
		err := initRenameFailure(errno)
		if errors.Is(err, errors.ErrUnsupported) || !errors.Is(err, errno) {
			t.Fatalf("renameat2 errno %d = %v, want a reported result that is not unsupported", errno, err)
		}
		want := fmt.Sprintf("renameat2: %v", errno)
		if err.Error() != want {
			t.Fatalf("renameat2 errno %d = %q, want %q", errno, err, want)
		}
	}
}

// TestInitFallsBackToLinkForUnsupportedNativeRename drives init with a native
// rename result injected exactly as the Linux binding reports it. The four
// unsupported results advance to the hard link, which still publishes without
// replacing. A collision keeps the existing refusal, and any other result ends
// the attempt without trying the link.
func TestInitFallsBackToLinkForUnsupportedNativeRename(t *testing.T) {
	selectInitPublicationOrder(t, true)
	const linuxEEXIST, linuxEIO = 17, 5
	for _, row := range []struct {
		name     string
		failure  error
		fallback bool
	}{
		{"EPERM", initRenameFailure(linuxEPERM), true},
		{"EINVAL", initRenameFailure(linuxEINVAL), true},
		{"ENOSYS", initRenameFailure(linuxENOSYS), true},
		{"EOPNOTSUPP", initRenameFailure(linuxEOPNOTSUPP), true},
		{"EEXIST", initRenameFailure(linuxEEXIST), false},
		{"EIO", initRenameFailure(linuxEIO), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			renameCalls, linkCalls := 0, 0
			var reported string
			err := initProject(root, newInitState(t), initHooks{
				rename: func(dir *os.Root, name string, _ os.FileInfo) error {
					renameCalls++
					reported = dir.Name()
					return row.failure
				},
				link: func(dir *os.Root, oldName, newName string) error {
					linkCalls++
					return dir.Link(oldName, newName)
				},
			})
			if renameCalls != 1 {
				t.Fatalf("native rename attempts = %d, want 1", renameCalls)
			}
			if row.fallback {
				if err != nil || linkCalls != 1 {
					t.Fatalf("init after unsupported native rename: link attempts = %d, err = %v", linkCalls, err)
				}
				requireOnlyStateFile(t, root)
				loaded, err := Load(root)
				if err != nil || loaded.Goal != newInitState(t).Goal {
					t.Fatalf("state published through the fallback link: goal = %q, err = %v", loaded.Goal, err)
				}
				return
			}
			if linkCalls != 0 {
				t.Fatalf("link was attempted after the native rename result %s", row.name)
			}
			want := fmt.Sprintf("mandala: E_IO: cannot publish state.json without replacing: %v\n", row.failure)
			if row.name == "EEXIST" {
				want = fmt.Sprintf("mandala: E_STATE_INVALID: state.json already exists in %q\n", reported)
			}
			requireInitDiagnostic(t, err, want)
			requireNoInitPublication(t, root)
		})
	}
}

// TestInitReportsUnsupportedRenameBeforeLinkFailure checks that a failed
// fallback reports the unsupported native rename ahead of the link failure,
// so the cause of the fallback is not lost.
func TestInitReportsUnsupportedRenameBeforeLinkFailure(t *testing.T) {
	selectInitPublicationOrder(t, true)
	root := t.TempDir()
	cause := initRenameFailure(linuxEINVAL)
	linkCalls := 0
	err := initProject(root, newInitState(t), initHooks{
		rename: func(*os.Root, string, os.FileInfo) error { return cause },
		link: func(dir *os.Root, oldName, newName string) error {
			linkCalls++
			return os.ErrPermission
		},
	})
	if linkCalls != 1 {
		t.Fatalf("link attempts = %d, want 1", linkCalls)
	}
	requireInitDiagnostic(t, err, fmt.Sprintf("mandala: E_IO: cannot publish state.json without replacing: %v; %v\n", cause, os.ErrPermission))
	requireNoInitPublication(t, root)
}
