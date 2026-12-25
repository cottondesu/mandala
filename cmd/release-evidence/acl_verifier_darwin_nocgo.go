//go:build darwin && !cgo

package main

import "errors"

// errACLVerifierUnavailable is set in the darwin build without cgo. The
// output rule of the collector cannot see extended ACL entries through the
// public Go APIs; that needs the Darwin SDK through cgo, which this build
// can never contain. No build has a macOS ACL verifier until an
// owner-approved cgo/SDK bridge exists: the darwin build with cgo sets no
// refusal and verifies no extended ACLs either (acl_verifier_other.go), so
// the diagnostic names the limitation and offers no rebuild. Instead of
// collecting below a directory whose ACLs it cannot verify, the command
// refuses a valid collection request after argument validation, before its
// first subprocess and before it creates any output; the output setup
// refuses direct calls the same way.
var errACLVerifierUnavailable = errors.New("cannot verify macOS extended ACLs in this build; this build refuses before creating any output, so no evidence was written; no macOS ACL verifier exists in any build until an owner-approved cgo/SDK bridge exists")
