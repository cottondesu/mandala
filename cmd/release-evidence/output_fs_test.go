package main

import (
	"fmt"
	"testing"
)

// TestDarwinOutputParentFilesystemSupported checks the Darwin allow-list as a
// pure decision over volume types and mount flags. The flag values marked
// "measured" are what fstatfs reported for disk images of that type.
func TestDarwinOutputParentFilesystemSupported(t *testing.T) {
	const (
		local       = darwinMntLocal
		journaled   = 0x00080000
		dontBrowse  = 0x00100000
		automounted = 0x00400000
	)
	cases := []struct {
		name    string
		fstype  string
		flags   uint64
		wantErr string // empty when the volume is supported
	}{
		{"apfs measured flags of the data volume", "apfs", 0x004909080, ""},
		{"apfs local volume", "apfs", local | journaled | automounted, ""},
		{"hfs+ local volume", "hfs", local | journaled, ""},
		{"apfs ignoring ownership", "apfs", local | journaled | darwinMntIgnoreOwnership, "the volume ignores file ownership"},
		{"apfs not local", "apfs", journaled, "the volume is not local"},
		{"apfs not local and ignoring ownership", "apfs", 0, "the volume is not local"},
		{"exfat measured flags", "exfat", 0x010301218, `file system type "exfat"`},
		{"ms-dos measured flags", "msdos", 0x010301218, `file system type "msdos"`},
		{"nfs", "nfs", local | automounted, `file system type "nfs"`},
		{"smbfs", "smbfs", local, `file system type "smbfs"`},
		{"autofs", "autofs", local | dontBrowse, `file system type "autofs"`},
		{"devfs", "devfs", local, `file system type "devfs"`},
		{"apfs case-sensitive variant", "ufsd_apfs", local | journaled, `file system type "ufsd_apfs"`},
		{"empty type", "", 0, `file system type ""`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := darwinFilesystemSupported(c.fstype, c.flags)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("a supported volume was refused: %v", err)
			case c.wantErr != "" && (err == nil || err.Error() != c.wantErr):
				t.Fatalf("refusal = %v, want %s", err, c.wantErr)
			}
		})
	}
}

// TestDarwinFilesystemName checks that a statfs type name is read up to its
// terminator and that a full field is read completely.
func TestDarwinFilesystemName(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"apfs", "apfs"},
		{"exfat", "exfat"},
		{"msdos", "msdos"},
		{"abcdefghijklmnop", "abcdefghijklmnop"},
		{"", ""},
	}
	for _, c := range cases {
		var field [16]int8
		for i, b := range []byte(c.name) {
			field[i] = int8(b)
		}
		if got := darwinFilesystemName(field); got != c.want {
			t.Errorf("darwinFilesystemName(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestLinuxOutputParentFilesystemSupported checks the Linux allow-list as a
// pure decision over statfs magic numbers: documented local types that enforce
// permission bits are accepted, and everything else is refused, including
// network providers, FUSE, and types that project FAT-family or exFAT modes.
func TestLinuxOutputParentFilesystemSupported(t *testing.T) {
	cases := []struct {
		magic   uint64
		wantErr string // empty when the file system is supported
	}{
		// The supported numbers are written out, so a changed constant is a
		// changed contract and fails here.
		{0xEF53, ""},                                    // ext2, ext3 and ext4
		{0x58465342, ""},                                // xfs
		{0x9123683E, ""},                                // btrfs
		{0x01021994, ""},                                // tmpfs
		{0x794C7630, ""},                                // overlayfs
		{0, "file system magic 0x0"},                    // statfs without a file system
		{0x6969, "file system magic 0x6969"},            // nfs
		{0x01021997, "file system magic 0x1021997"},     // 9p
		{0xFF534D42, "file system magic 0xFF534D42"},    // cifs
		{0x517B, "file system magic 0x517B"},            // smb
		{0x5346544E, "file system magic 0x5346544E"},    // ntfs
		{0x65735546, "file system magic 0x65735546"},    // fuse and fuseblk
		{0x4D44, "file system magic 0x4D44"},            // vfat and msdos
		{0x2011BAB0, "file system magic 0x2011BAB0"},    // exfat
		{0x9660, "file system magic 0x9660"},            // iso9660
		{0x2FC12FC1, "file system magic 0x2FC12FC1"},    // zfs
		{0xDEADBEEF, "file system magic 0xDEADBEEF"},    // an unregistered number
		{linuxExtMagic + 1, "file system magic 0xEF54"}, // next to the ext magic
		{linuxOverlayfsMagic + 1, "file system magic 0x794C7631"},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("0x%X", c.magic), func(t *testing.T) {
			err := linuxFilesystemSupported(c.magic)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("a supported file system was refused: %v", err)
			case c.wantErr != "" && (err == nil || err.Error() != c.wantErr):
				t.Fatalf("refusal = %v, want %s", err, c.wantErr)
			}
		})
	}
}
