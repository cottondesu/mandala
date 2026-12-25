package main

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestOutputDirWindowsNativeRefusals(t *testing.T) {
	base := reproResolvedTempDir(t)
	source := reproDir(t, base, "source")
	outside := reproDir(t, base, "outside")
	reproSentinelFile(t, outside)
	sentinel := reproSnapshot(t, outside)

	t.Run("permission denied", func(t *testing.T) {
		anchor, err := os.Open(base)
		if err != nil {
			t.Fatal(err)
		}
		defer anchor.Close()
		// Everyone can read, search and delete the fixture. No principal
		// has FILE_ADD_SUBDIRECTORY, including its owner and administrators.
		descriptor, err := windowsSecurityDescriptor("D:P(A;;GRGXSD;;;WD)")
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.LocalFree(descriptor)
		parent, err := ntCreateOutputDirectory(anchor, "read-only-parent", descriptor)
		if err != nil {
			t.Fatal(err)
		}
		if err := parent.Close(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(base, "read-only-parent", "evidence")
		if out, err := createOutputDir(path, source); out != nil || !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("permission refusal = %v, %v", out, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("permission refusal created evidence: %v", err)
		}
		reproAssertUntouched(t, outside, sentinel, "permission refusal leaves outside files intact")
	})

	t.Run("parent reparse substituted before walk", func(t *testing.T) {
		parent := reproDir(t, base, "original-parent")
		reproMakeWindowsJunction(t, filepath.Join(base, "junction"), outside)
		path := filepath.Join(parent, "evidence")
		moved := filepath.Join(base, "moved-parent")
		out, err := establishOutputDir(path, source, outputSetupHooks{
			beforeParentWalk: func(string) error {
				if err := os.Rename(parent, moved); err != nil {
					return err
				}
				return os.Rename(filepath.Join(base, "junction"), parent)
			},
		})
		if out != nil || err == nil || !strings.Contains(err.Error(), errNotRealDirectory.Error()) {
			t.Fatalf("reparse refusal = %v, %v", out, err)
		}
		if _, err := os.Lstat(filepath.Join(moved, "evidence")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("reparse refusal created evidence in moved parent: %v", err)
		}
		reproAssertUntouched(t, outside, sentinel, "a reparse substitution cannot redirect writes")
	})

	t.Run("sharing violation", func(t *testing.T) {
		parent := reproDir(t, base, "busy-parent")
		f := openWindowsTestDirectory(t, parent, syscall.GENERIC_READ, 0)
		path := filepath.Join(parent, "evidence")
		out, err := createOutputDir(path, source)
		if out != nil || err == nil || !strings.Contains(err.Error(), syscall.Errno(32).Error()) {
			t.Fatalf("sharing refusal = %v, %v", out, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("sharing refusal created evidence: %v", err)
		}
		control, err := createOutputDir(path, source)
		if err != nil {
			t.Fatalf("same request without the sharing restriction: %v", err)
		}
		control.Close()
		reproAssertUntouched(t, outside, sentinel, "the sharing violation leaves outside files intact")
	})
}

func openWindowsTestDirectory(t *testing.T, path string, access, share uint32) *os.File {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, access, share, nil, syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	t.Cleanup(func() { f.Close() })
	return f
}

func reproMakeWindowsJunction(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	f := openWindowsTestDirectory(t, path, syscall.GENERIC_WRITE, 0)
	defer f.Close()
	substitute, err := syscall.UTF16FromString(`\??\` + target)
	if err != nil {
		t.Fatal(err)
	}
	display, err := syscall.UTF16FromString(target)
	if err != nil {
		t.Fatal(err)
	}

	// REPARSE_DATA_BUFFER for IO_REPARSE_TAG_MOUNT_POINT. Offsets into
	// PathBuffer are in bytes and the stored lengths exclude terminators.
	data := make([]byte, 16+2*(len(substitute)+len(display)))
	binary.LittleEndian.PutUint32(data[0:], 0xa0000003)
	binary.LittleEndian.PutUint16(data[4:], uint16(len(data)-8))
	binary.LittleEndian.PutUint16(data[10:], uint16(2*(len(substitute)-1)))
	binary.LittleEndian.PutUint16(data[12:], uint16(2*len(substitute)))
	binary.LittleEndian.PutUint16(data[14:], uint16(2*(len(display)-1)))
	for i, ch := range append(substitute, display...) {
		binary.LittleEndian.PutUint16(data[16+2*i:], ch)
	}
	const fsctlSetReparsePoint = 0x000900a4
	var bytesReturned uint32
	if err := syscall.DeviceIoControl(syscall.Handle(f.Fd()), fsctlSetReparsePoint,
		&data[0], uint32(len(data)), nil, 0, &bytesReturned, nil); err != nil {
		t.Fatalf("set junction reparse point: %v", err)
	}
}

func TestOutputDirWindowsDACLQueryFailure(t *testing.T) {
	base := reproResolvedTempDir(t)
	outside := reproDir(t, base, "outside")
	reproSentinelFile(t, outside)
	before := reproSnapshot(t, outside)
	parent, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	parentFile, err := parent.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer parentFile.Close()
	created, err := createWindowsOutputDir(parentFile, "evidence")
	if err != nil {
		t.Fatal(err)
	}
	defer created.Close()

	path := filepath.Join(base, "evidence")
	const fileReadAttributes = 0x80
	f := openWindowsTestDirectory(t, path, fileReadAttributes, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE)
	if _, err := readWindowsFileSecurity(f); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("query without READ_CONTROL = %v, want access denied", err)
	}
	o := &outputDir{parent: parent, base: "evidence", path: path}
	if err := o.acceptWindowsOutputDir(f); o.child != nil || err == nil || !strings.Contains(err.Error(), "GetSecurityInfo") {
		t.Fatalf("the DACL read error did not stop the handoff: %v", err)
	}
	if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
		t.Fatalf("failed DACL query left evidence artifacts: %v (%v)", entries, err)
	}
	reproAssertUntouched(t, outside, before, "DACL query failure leaves outside files intact")

	if err := o.acceptWindowsOutputDir(created); err != nil {
		t.Fatalf("same directory with READ_CONTROL: %v", err)
	}
	o.child.Close()
}

func TestCollectWindowsPartialEvidenceACL(t *testing.T) {
	source, parent, out := reproOutputDir(t)
	outside := reproDir(t, filepath.Dir(parent), "outside")
	reproSentinelFile(t, outside)
	before := reproSnapshot(t, outside)
	r := &scriptedRunner{script: baseScript()}
	c := reproCollector(out, source, r)

	var refused string
	c.openFile = func(root *os.Root, name string, flag int) (evidenceSink, error) {
		if refused == "" && strings.HasSuffix(name, ".stderr") {
			refused = name
			// Produce a real exclusive-create failure on NTFS. The
			// already-created entry must not be truncated or deleted.
			if err := root.WriteFile(name, []byte("keep this file"), evidenceFilePerm); err != nil {
				t.Fatal(err)
			}
		}
		return root.OpenFile(name, flag, evidenceFilePerm)
	}
	if err := reproCollect(t, c); refused == "" || !errors.Is(err, fs.ErrExist) {
		t.Fatalf("mid-creation failure = %v for %q", err, refused)
	}
	if len(r.calls) != 1 || c.Manifest().ReleaseStatus != StatusRUNNING {
		t.Fatalf("collector continued after the failed creation: %d commands, %v", len(r.calls), c.Manifest().ReleaseStatus)
	}
	if data, err := out.child.ReadFile(refused); err != nil || string(data) != "keep this file" {
		t.Fatalf("existing capture changed: %q (%v)", data, err)
	}
	owner, err := effectiveWindowsSID()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{owner, "S-1-5-18", "S-1-5-32-544"}
	entries, err := os.ReadDir(out.path)
	if err != nil || len(entries) != 4 {
		t.Fatalf("partial artifacts = %v (%v), want reports and both capture entries", entries, err)
	}
	for _, name := range []string{"manifest.json", "summary.md", strings.TrimSuffix(refused, ".stderr") + ".stdout", refused} {
		f, err := out.child.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		d, err := readWindowsFileSecurity(f)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.LocalFree(d.handle)
		assertWindowsEvidenceACL(t, d, want, false)
	}
	reproAssertUntouched(t, outside, before, "partial creation leaves outside files intact")
}
