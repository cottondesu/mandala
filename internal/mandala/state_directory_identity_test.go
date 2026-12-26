package mandala

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectoryIdentityFollowsEntityAfterEntryReplacement(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "original")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	original := directoryIdentity(t, dir)
	moved := dir + ".old"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(original, directoryIdentity(t, moved)) {
		t.Fatal("the original directory identity did not follow the rename")
	}
	if os.SameFile(original, directoryIdentity(t, dir)) {
		t.Fatal("the replacement directory matched the original identity")
	}
}
