package main

import "testing"

// requireACLVerifier skips a test that establishes an output directory. The
// darwin build without cgo refuses every such request
// (acl_verifier_darwin_nocgo.go); what that build does instead is tested in
// acl_verifier_darwin_nocgo_test.go. Elsewhere it does nothing.
func requireACLVerifier(t *testing.T) {
	t.Helper()
	if errACLVerifierUnavailable != nil {
		t.Skipf("%v", errACLVerifierUnavailable)
	}
}
