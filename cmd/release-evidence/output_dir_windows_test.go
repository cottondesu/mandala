package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestOutputDirWindowsLocalTemp(t *testing.T) {
	source, parent, out := reproOutputDir(t)
	if !out.establishmentVerified {
		t.Fatal("the default runner temp path did not establish Windows protection")
	}
	c := reproCollector(out, source, &scriptedRunner{script: baseScript()})
	if err := reproCollect(t, c); err != nil {
		t.Fatal(err)
	}
	if c.Manifest().ReleaseStatus != StatusPASS || c.Manifest().OutputDir != filepath.Join(parent, "evidence") {
		t.Fatalf("release status %v, output_dir %q", c.Manifest().ReleaseStatus, c.Manifest().OutputDir)
	}
	reproAssertCompleteEvidence(t, out.path, c.Manifest(), 24)

	before := reproSnapshot(t, parent)
	_, err := createOutputDir(out.path, source)
	want := fmt.Sprintf("-output %s already exists; earlier evidence is never overwritten, choose a new unique directory", out.path)
	if err == nil || err.Error() != want {
		t.Fatalf("collision diagnostic = %v, want %q", err, want)
	}
	reproAssertUntouched(t, parent, before, "an existing evidence directory is never modified")

	// Exercise the native collision independently of the diagnostic preflight.
	parentHandle, err := out.parent.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer parentHandle.Close()
	if duplicate, err := createWindowsOutputDir(parentHandle, out.base); !errors.Is(err, fs.ErrExist) {
		if duplicate != nil {
			duplicate.Close()
		}
		t.Fatalf("native exclusive create returned %v, want already exists", err)
	}
}

func TestOutputDirWindowsAnchoredCreate(t *testing.T) {
	base := reproResolvedTempDir(t)
	original := reproDir(t, base, "parent")
	moved := filepath.Join(base, "parent-moved")

	anchor, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer anchor.Close()
	parent, err := anchor.Open("parent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { parent.Close() }()
	if err := os.Rename(original, moved); err != nil {
		if !isSharingViolation(err) {
			t.Fatal(err)
		}
		parent.Close()
		if err := os.Rename(original, moved); err != nil {
			t.Fatalf("same rename without a held handle: %v", err)
		}
		parent, err = anchor.Open("parent-moved")
		if err != nil {
			t.Fatal(err)
		}
	}
	reproDir(t, base, "parent")
	reproSentinelFile(t, original)
	before := reproSnapshot(t, original)

	// Give the held object a stale name even if the rename required closing
	// the original handle. A by-name create would hit the empty decoy slot.
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		t.Fatal(err)
	}
	var duplicate syscall.Handle
	if err := syscall.DuplicateHandle(process, syscall.Handle(parent.Fd()), process,
		&duplicate, 0, false, syscall.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	staleName := os.NewFile(uintptr(duplicate), original)
	defer staleName.Close()
	if err := requireLocalNTFS(staleName); err != nil {
		t.Fatal(err)
	}
	created, err := createWindowsOutputDir(staleName, "evidence")
	if err != nil {
		t.Fatal(err)
	}
	defer created.Close()
	info, err := created.Stat()
	if err != nil {
		t.Fatal(err)
	}
	rootedParent, err := os.OpenRoot(moved)
	if err != nil {
		t.Fatal(err)
	}
	defer rootedParent.Close()
	entry, err := rootedParent.Lstat("evidence")
	if err != nil || !os.SameFile(info, entry) {
		t.Fatalf("the child is missing from the held parent: %v", err)
	}
	reproAssertUntouched(t, original, before, "the original parent pathname is never used as the create target")
}

func TestOutputDirWindowsRejectsSubstitution(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	parentPath := reproDir(t, base, "parent")
	path := filepath.Join(parentPath, "evidence")
	moved := filepath.Join(parentPath, "created")
	decoy := reproDir(t, parentPath, "decoy")
	reproSentinelFile(t, decoy)
	before := reproSnapshot(t, decoy)

	var heldParent *os.Root
	_, err := establishOutputDir(path, source, outputSetupHooks{afterMkdir: func(parent *os.Root, leaf string) error {
		heldParent = parent
		if err := reproMoveDir(t, path, moved); err != nil {
			return err
		}
		return os.Rename(decoy, path)
	}})
	if heldParent == nil {
		t.Fatalf("native creation never reached the handoff: %v", err)
	}
	if _, closedErr := heldParent.Lstat("evidence"); !errors.Is(closedErr, os.ErrClosed) {
		t.Fatalf("the parent handle was left open: %v", closedErr)
	}
	if errors.Is(err, errReproSharingDenied) {
		if err := os.Rename(path, moved); err != nil {
			t.Fatalf("same rename without a held handle: %v", err)
		}
		reproAssertUntouched(t, decoy, before, "sharing denied before the replacement")
	} else {
		want := (&outputDir{path: path}).errChanged().Error()
		if err == nil || err.Error() != want {
			t.Fatalf("substitution diagnostic = %v, want %q", err, want)
		}
		reproAssertUntouched(t, path, before, "the replacement accepts no evidence")
	}
	if entries, err := os.ReadDir(moved); err != nil || len(entries) != 0 {
		t.Fatalf("the created directory holds %d entries (%v), want no evidence", len(entries), err)
	}

	// Always check the handoff with two distinct native-create handles, even
	// if the actual rename could not happen. Both entries have the same DACL
	// and owner, so rejecting the second depends on their different identities.
	t.Run("distinct native identity", func(t *testing.T) {
		parent, err := os.OpenRoot(parentPath)
		if err != nil {
			t.Fatal(err)
		}
		defer parent.Close()
		parentHandle, err := parent.Open(".")
		if err != nil {
			t.Fatal(err)
		}
		defer parentHandle.Close()
		created, err := createWindowsOutputDir(parentHandle, "first")
		if err != nil {
			t.Fatal(err)
		}
		defer created.Close()
		replacement, err := createWindowsOutputDir(parentHandle, "second")
		if err != nil {
			t.Fatal(err)
		}
		defer replacement.Close()
		out := &outputDir{path: filepath.Join(parentPath, "second"), base: "second", parent: parent}
		before := reproSnapshot(t, parentPath)
		if err := out.openRetainedChild(created); err == nil || err.Error() != out.errChanged().Error() {
			if out.child != nil {
				out.child.Close()
			}
			t.Fatalf("distinct native-created child was accepted or misdiagnosed: %v", err)
		}
		reproAssertUntouched(t, parentPath, before, "the handoff refuses the other native-created directory")
	})
}

func TestOutputDirWindowsProtectedACL(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	root, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Give the fixture parent an inheritable Everyone ACE. It must propagate
	// into an ordinary child and artifact, and stop at the evidence directory.
	descriptor, err := windowsSecurityDescriptor("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.LocalFree(descriptor)
	parent, err := ntCreateOutputDirectory(root, "public-parent", descriptor)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	parentPath := filepath.Join(base, "public-parent")
	control := reproDir(t, parentPath, "control")
	controlFile := filepath.Join(control, "control.txt")
	if err := os.WriteFile(controlFile, []byte("control"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := createOutputDir(filepath.Join(parentPath, "evidence"), source)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	c := reproCollector(out, source, &scriptedRunner{script: baseScript()})
	if err := reproCollect(t, c); err != nil {
		t.Fatal(err)
	}
	if c.Manifest().ReleaseStatus != StatusPASS {
		t.Fatalf("release status = %v, want PASS", c.Manifest().ReleaseStatus)
	}

	checkAccess := windowsUnrelatedAccessCheck(t)
	for _, tc := range []struct {
		name, path string
		root       *os.Root
		public     bool
		protected  bool
	}{
		{name: "control directory", path: control, public: true},
		{name: "control artifact", path: controlFile, public: true},
		{name: "evidence directory", root: out.child, path: ".", protected: true},
		{name: "evidence artifact", root: out.child, path: "manifest.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := os.Open
			if tc.root != nil {
				open = tc.root.Open
			}
			f, err := open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			getSecurityInfo := advapi32.NewProc("GetSecurityInfo")
			getDescriptorControl := advapi32.NewProc("GetSecurityDescriptorControl")
			var descriptor syscall.Handle
			const descriptorParts = 1 | 2 | 4 // OWNER, GROUP and DACL_SECURITY_INFORMATION
			const seFileObject = 1
			status, _, _ := getSecurityInfo.Call(f.Fd(), seFileObject, descriptorParts,
				0, 0, 0, 0, uintptr(unsafe.Pointer(&descriptor)))
			runtime.KeepAlive(f)
			if status != 0 || descriptor == 0 {
				t.Fatalf("GetSecurityInfo: %v", syscall.Errno(status))
			}
			defer syscall.LocalFree(descriptor)
			if tc.protected {
				var control uint16
				var revision uint32
				ok, _, err := getDescriptorControl.Call(uintptr(descriptor), uintptr(unsafe.Pointer(&control)), uintptr(unsafe.Pointer(&revision)))
				const seDACLProtected = 0x1000
				if ok == 0 || control&seDACLProtected == 0 {
					t.Fatalf("directory DACL is not protected: control %#x (%v)", control, err)
				}
			}
			checkAccess(t, descriptor, tc.public)
		})
	}
}

type authzAccessRequest struct {
	desiredAccess        uint32
	principalSelfSID     *syscall.SID
	objectTypeList       unsafe.Pointer
	objectTypeListLength uint32
	optionalArguments    unsafe.Pointer
}

type authzAccessReply struct {
	resultListLength  uint32
	grantedAccessMask *uint32
	saclEvaluation    *uint32
	resultError       *uint32
}

// Evaluate the ACL against a synthetic unrelated user and ordinary local
// groups with Windows Authz. This uses the real descriptor from each held
// object and requires no account provisioning or privileges on the runner.
func windowsUnrelatedAccessCheck(t *testing.T) func(*testing.T, syscall.Handle, bool) {
	t.Helper()
	systemDirectory := kernel32.NewProc("GetSystemDirectoryW")
	var dir [260]uint16
	n, _, err := systemDirectory.Call(uintptr(unsafe.Pointer(&dir[0])), uintptr(len(dir)))
	if n == 0 || n >= uintptr(len(dir)) {
		t.Fatalf("GetSystemDirectoryW: %v", err)
	}
	authz := syscall.NewLazyDLL(filepath.Join(syscall.UTF16ToString(dir[:n]), "authz.dll"))
	initManager := authz.NewProc("AuthzInitializeResourceManager")
	initContext := authz.NewProc("AuthzInitializeContextFromSid")
	addSIDs := authz.NewProc("AuthzAddSidsToContext")
	accessCheck := authz.NewProc("AuthzAccessCheck")

	var manager syscall.Handle
	const noAudit = 1
	ok, _, err := initManager.Call(noAudit, 0, 0, 0, 0, uintptr(unsafe.Pointer(&manager)))
	if ok == 0 {
		t.Fatalf("AuthzInitializeResourceManager: %v", err)
	}
	t.Cleanup(func() { authz.NewProc("AuthzFreeResourceManager").Call(uintptr(manager)) })

	sid := windowsTestSID(t, "S-1-5-21-987654321-123456789-987654321-1001")
	var context syscall.Handle
	const skipTokenGroups = 2
	// The identifier is an eight-byte LUID passed by value.
	if unsafe.Sizeof(uintptr(0)) == 4 {
		ok, _, err = initContext.Call(skipTokenGroups, uintptr(unsafe.Pointer(sid)), uintptr(manager),
			0, 0, 0, 0, uintptr(unsafe.Pointer(&context)))
	} else {
		ok, _, err = initContext.Call(skipTokenGroups, uintptr(unsafe.Pointer(sid)), uintptr(manager),
			0, 0, 0, uintptr(unsafe.Pointer(&context)))
	}
	if ok == 0 {
		t.Fatalf("AuthzInitializeContextFromSid: %v", err)
	}
	t.Cleanup(func() { authz.NewProc("AuthzFreeContext").Call(uintptr(context)) })

	const groupEnabled = 4
	groups := []syscall.SIDAndAttributes{
		{Sid: windowsTestSID(t, "S-1-1-0"), Attributes: groupEnabled},      // Everyone
		{Sid: windowsTestSID(t, "S-1-5-11"), Attributes: groupEnabled},     // Authenticated Users
		{Sid: windowsTestSID(t, "S-1-5-32-545"), Attributes: groupEnabled}, // BUILTIN\\Users
	}
	var ordinaryContext syscall.Handle
	ok, _, err = addSIDs.Call(uintptr(context), uintptr(unsafe.Pointer(&groups[0])), uintptr(len(groups)),
		0, 0, uintptr(unsafe.Pointer(&ordinaryContext)))
	if ok == 0 {
		t.Fatalf("AuthzAddSidsToContext: %v", err)
	}
	t.Cleanup(func() { authz.NewProc("AuthzFreeContext").Call(uintptr(ordinaryContext)) })

	return func(t *testing.T, descriptor syscall.Handle, public bool) {
		t.Helper()
		for _, right := range []uint32{1, 2, 4, 0x40, 0x10000, 0x40000, 0x80000} {
			var granted, result uint32
			request := authzAccessRequest{desiredAccess: right}
			reply := authzAccessReply{resultListLength: 1, grantedAccessMask: &granted, resultError: &result}
			ok, _, err := accessCheck.Call(0, uintptr(ordinaryContext), uintptr(unsafe.Pointer(&request)), 0,
				uintptr(descriptor), 0, 0, uintptr(unsafe.Pointer(&reply)), 0)
			if ok == 0 {
				t.Fatalf("AuthzAccessCheck: %v", err)
			}
			if public && (result != 0 || granted&right == 0) ||
				!public && (result != uint32(syscall.ERROR_ACCESS_DENIED) || granted&right != 0) {
				t.Errorf("public=%v, requested %#x, granted %#x, status %v", public, right, granted, syscall.Errno(result))
			}
		}
	}
}

func windowsTestSID(t *testing.T, literal string) *syscall.SID {
	t.Helper()
	sid, err := syscall.StringToSid(literal)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func TestOutputDirWindowsRefusesUnsupportedPlacement(t *testing.T) {
	// Exercise UNC refusal without connecting to a share.
	out := &outputDir{parentPath: `\\server\share\parent`}
	if err := establishmentTrust(out, "", outputSetupHooks{}); err == nil || !strings.Contains(err.Error(), "local NTFS volume is required") {
		t.Fatalf("UNC refusal = %v", err)
	}

	base := reproResolvedTempDir(t)
	parent, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	before := reproSnapshot(t, base)
	for _, leaf := range []string{"NUL", "evidence:stream", "evidence.", "evidence ", "..", `nested\evidence`} {
		created, err := createWindowsOutputDir(parent, leaf)
		if created != nil {
			created.Close()
		}
		if !errors.Is(err, errUnsupportedPathForm) {
			t.Errorf("invalid leaf %q was accepted or misdiagnosed: %v", leaf, err)
		}
	}
	reproAssertUntouched(t, base, before, "unsupported Windows names create nothing")
}
