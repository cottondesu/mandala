package main

import "testing"

// outOfScopeFilesystemRefusal has no macOS form: the only filesystem a test
// process can create a directory on is the local APFS volume that the design
// admits, so the filesystem allow-list is verified there by the collector's
// own filesystem tests rather than through the binary.
func outOfScopeFilesystemRefusal(t *testing.T, binary string) {
	t.Helper()
}
