//go:build darwin && !cgo

package main

import "errors"

// errACLVerifierUnavailable is set in the darwin build without cgo. The
// output rule of the collector cannot see extended ACL entries through the
// public Go APIs; that needs the Darwin SDK through cgo, which this build
// can never contain. Instead of collecting below a directory whose ACLs it
// cannot verify, the command refuses a valid collection request before its
// first subprocess, and the output setup refuses direct calls.
var errACLVerifierUnavailable = errors.New("cannot verify macOS extended ACLs in this build; rebuild release-evidence with CGO_ENABLED=1 and the macOS SDK; no evidence was written")
